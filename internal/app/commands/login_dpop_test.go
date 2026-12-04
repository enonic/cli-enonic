package commands

import (
	"cli-enonic/internal/app/commands/common"
	"cli-enonic/internal/app/commands/remote"
	"cli-enonic/internal/app/util"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

func init() {
	// no test may touch the keychain of the machine it runs on
	keyring.MockInit()
}

func TestLoginWithDpopNeedsAServerThatOffersIt(t *testing.T) {
	xp := newFakeXp(t)
	run := loginApp(t, xp)

	err := run("login", "--dpop")
	if err == nil || !strings.Contains(err.Error(), "does not offer DPoP") {
		t.Fatalf("got %v", err)
	}
	if len(xp.askedScopes) != 0 || xp.logins != 0 {
		t.Fatal("the login was started all the same")
	}
	if common.HasAccessToken(remote.GetActiveRemote()) {
		t.Fatal("a login was kept")
	}

	// a server that takes proofs in another algorithm only does not offer it either
	xp.dpopAlgs = []string{"RS256"}
	if err := run("login", "--dpop"); err == nil || !strings.Contains(err.Error(), "ES256") {
		t.Fatalf("got %v", err)
	}
}

func TestLoginWithDpopKeepsTheKeyWithTheLogin(t *testing.T) {
	xp := newFakeXp(t)
	xp.dpopAlgs = []string{"ES256"}
	run := loginApp(t, xp)
	t.Setenv(common.DPOP_KEY_STORE_ENV_VAR, common.DPOP_KEY_STORE_FILE)

	if err := run("login", "--dpop"); err != nil {
		t.Fatal(err)
	}
	if len(xp.proofs) != 1 || strings.Count(xp.proofs[0], ".") != 2 {
		t.Fatalf("token requests carried the proofs %q", xp.proofs)
	}
	first := common.StoredAccessToken(remote.GetActiveRemote())
	if first == nil || !first.IsDpop() || first.DpopKeyStore != common.DPOP_KEY_STORE_FILE || first.DpopKey == "" {
		t.Fatalf("stored login %+v", first)
	}

	// a login without --dpop is not bound, and each bound login has its own key
	if err := run("login"); err != nil {
		t.Fatal(err)
	}
	if plain := common.StoredAccessToken(remote.GetActiveRemote()); plain == nil || plain.IsDpop() || plain.DpopKey != "" || plain.DpopKeyStore != "" {
		t.Fatalf("stored login %+v", plain)
	}
	if xp.proofs[1] != "" {
		t.Fatalf("a login without --dpop sent the proof %q", xp.proofs[1])
	}
	if err := run("login", "--dpop"); err != nil {
		t.Fatal(err)
	}
	if second := common.StoredAccessToken(remote.GetActiveRemote()); second == nil || second.DpopKey == "" || second.DpopKey == first.DpopKey {
		t.Fatalf("the key of the first login was used again: %+v", second)
	}
}

func TestLoginWithDpopKeepsTheKeyInTheKeychain(t *testing.T) {
	xp := newFakeXp(t)
	xp.dpopAlgs = []string{"ES256"}
	run := loginApp(t, xp)
	t.Setenv(common.DPOP_KEY_STORE_ENV_VAR, common.DPOP_KEY_STORE_KEYCHAIN)
	keyring.MockInit()

	if err := run("login", "--dpop"); err != nil {
		t.Fatal(err)
	}
	stored := common.StoredAccessToken(remote.GetActiveRemote())
	if stored == nil || !stored.IsDpop() || stored.DpopKeyStore != common.DPOP_KEY_STORE_KEYCHAIN || stored.DpopKey != "" {
		t.Fatalf("stored login %+v", stored)
	}
	if err := run("logout"); err != nil {
		t.Fatal(err)
	}
	if len(xp.revoked) != 1 || xp.revoked[0].Get("token") != "rt1" {
		t.Fatalf("revoked %v", xp.revoked)
	}
}

func TestLoginThatCannotBeKeptIsEnded(t *testing.T) {
	xp := newFakeXp(t)
	xp.dpopAlgs = []string{"ES256"}
	run := loginApp(t, xp)
	// a file where the directory of the logins goes, so the login cannot be saved
	tokens := util.GetInEnonicDir("tokens")
	if err := os.MkdirAll(filepath.Dir(tokens), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokens, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}

	if err := run("login", "--dpop"); err == nil || !strings.Contains(err.Error(), "Could not save access token") {
		t.Fatalf("got %v", err)
	}
	if len(xp.revoked) != 1 || xp.revoked[0].Get("token") != "rt1" {
		t.Fatalf("the login was left behind at the server, revoked %v", xp.revoked)
	}
}

func TestLoginWithDpopRefusesAKeychainThatCannotBeUsedBeforeLoggingIn(t *testing.T) {
	xp := newFakeXp(t)
	xp.dpopAlgs = []string{"ES256"}
	run := loginApp(t, xp)
	t.Setenv(common.DPOP_KEY_STORE_ENV_VAR, common.DPOP_KEY_STORE_KEYCHAIN)
	keyring.MockInitWithError(errors.New("no keychain here"))
	t.Cleanup(keyring.MockInit)

	if err := run("login", "--dpop"); err == nil || !strings.Contains(err.Error(), "no keychain here") {
		t.Fatalf("got %v", err)
	}
	if xp.logins != 0 || len(xp.askedScopes) != 0 {
		t.Fatal("the login was started all the same")
	}
}

func TestLoginWithDpopRefusesAnUnknownKeyStoreBeforeLoggingIn(t *testing.T) {
	xp := newFakeXp(t)
	xp.dpopAlgs = []string{"ES256"}
	run := loginApp(t, xp)
	t.Setenv(common.DPOP_KEY_STORE_ENV_VAR, "vault")

	if err := run("login", "--dpop"); err == nil || !strings.Contains(err.Error(), common.DPOP_KEY_STORE_ENV_VAR) {
		t.Fatalf("got %v", err)
	}
	if xp.logins != 0 || len(xp.askedScopes) != 0 {
		t.Fatal("the login was started all the same")
	}
}
