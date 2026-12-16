package common

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

func lockFileOf(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".lock")
}

func TestTokenLockLetsOneUpdateRunAtATime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens", "prod.json")
	var running, overlaps, done atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			withTokenLock(path, func() error {
				if running.Add(1) > 1 {
					overlaps.Add(1)
				}
				time.Sleep(time.Millisecond)
				running.Add(-1)
				done.Add(1)
				return nil
			})
		}()
	}
	wg.Wait()

	if overlaps.Load() != 0 || done.Load() != 20 {
		t.Fatalf("%d of 20 updates ran, %d of them while another did", done.Load(), overlaps.Load())
	}
	if _, err := os.Stat(lockFileOf(path)); !os.IsNotExist(err) {
		t.Fatalf("the lock was left behind: %v", err)
	}
}

func TestTokenLockOfACommandThatIsGoneIsTakenOver(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prod.json")
	lock := lockFileOf(path)
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}

	ran := false
	if err := withTokenLock(path, func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("ran %v, %v", ran, err)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("the lock was left behind: %v", err)
	}
}

// A refresh finds the login it refreshed still in the file, and writes it back refreshed. A login made by another
// command in between replaces the file and removes the key of the login it replaced. The refresh must then leave
// the file alone: written back, the refreshed login would name a key that is gone
func TestRefreshDoesNotWriteBackOverALoginMadeMeanwhile(t *testing.T) {
	setupTokenTest(t, true)
	keychain(t)
	onOperatingSystem(t, "darwin")
	xp := newDpopXp(t)
	target := envTarget(t, "prod", "https://prod.example")

	refreshedKey := newTestKey(t)
	expired := xp.boundLogin(refreshedKey, "stale")
	expired.ExpiresAt = 0
	if err := SaveAccessToken(target, expired); err != nil {
		t.Fatal(err)
	}
	xp.bind(refreshedKey, "stale")
	path, _ := tokenFileOf(t, target)
	refreshedId := keychainIdOf(t, target)

	// another command holds the lock of the file while the refresh is made
	if err := os.WriteFile(lockFileOf(path), nil, 0600); err != nil {
		t.Fatal(err)
	}
	refreshed := make(chan string)
	go func() { refreshed <- getAccessToken(nil, target) }()
	for xp.issuedTokens() == 0 {
		time.Sleep(time.Millisecond)
	}

	// that command is a login: it writes its login, lets go of the lock and removes the key of the one it replaced
	madeMeanwhile := xp.boundLogin(newTestKey(t), "new")
	madeMeanwhile.RefreshToken = "rt-new"
	madeMeanwhile.Resource = mgmtKey(&target.Url.URL)
	if err := storeDpopKey(path, madeMeanwhile); err != nil {
		t.Fatal(err)
	}
	if err := writeToken(path, madeMeanwhile); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lockFileOf(path)); err != nil {
		t.Fatal(err)
	}
	if err := keyring.Delete("enonic-cli-dpop", refreshedId); err != nil {
		t.Fatal(err)
	}

	if got := <-refreshed; got == "" {
		t.Fatal("the command that refreshed got no access token for its own request")
	}
	_, fields := tokenFileOf(t, target)
	if fields["refreshToken"] != "rt-new" || fields["dpopKeyId"] != madeMeanwhile.DpopKeyId {
		t.Fatalf("the refreshed login was written back over the login made meanwhile: %v", fields)
	}
	if login := activeLogin(nil, target); login == nil || login.dpop.Thumbprint() != madeMeanwhile.dpop.Thumbprint() {
		t.Fatalf("the login made meanwhile is not usable: %+v", login)
	}
}

func TestKeychainIsWrittenToBeforeALoginIsStartedWithIt(t *testing.T) {
	setupTokenTest(t, true)
	keychain(t)
	onOperatingSystem(t, "linux")
	t.Setenv(DPOP_KEY_STORE_ENV_VAR, DPOP_KEY_STORE_KEYCHAIN)
	// an entry left under the probe's name, e.g. by a command with the same process id that was stopped
	if err := keyring.Set("enonic-cli-dpop", dpopKeychainProbe(), "left behind"); err != nil {
		t.Fatal(err)
	}

	if err := CheckDpopKeyStore(); err != nil {
		t.Fatal(err)
	}
	if _, err := keyring.Get("enonic-cli-dpop", dpopKeychainProbe()); err != keyring.ErrNotFound {
		t.Fatalf("the entry written to try the keychain was left in it: %v", err)
	}
}
