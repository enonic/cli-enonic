package common

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/zalando/go-keyring"
)

// DPOP_KEY_STORE_ENV_VAR chooses where the key of a DPoP login is kept: DPOP_KEY_STORE_KEYCHAIN or
// DPOP_KEY_STORE_FILE. Without it, the macOS Keychain on macOS and the login's token file elsewhere
const DPOP_KEY_STORE_ENV_VAR = "ENONIC_CLI_DPOP_KEY_STORE"

// DPOP_KEY_STORE_KEYCHAIN keeps the key in the credential store of the operating system: the macOS Keychain,
// the Windows Credential Manager, or the Secret Service on Linux
const DPOP_KEY_STORE_KEYCHAIN = "keychain"

// DPOP_KEY_STORE_FILE keeps the key in the login's token file, beside its refresh token
const DPOP_KEY_STORE_FILE = "file"

// the service the keys are filed under in the credential store; the account is the name of the login's token file
const dpopKeychainService = "enonic-cli-dpop"

// dpopKeyStore keeps the private key of a login
type dpopKeyStore interface {
	name() string
	// available tells why the store cannot be used, or nil if it can
	available() error
	save(account, key string, token *AccessToken) error
	load(account string, token *AccessToken) (string, error)
	remove(account string) error
}

type keychainKeyStore struct{}

func (keychainKeyStore) name() string {
	return DPOP_KEY_STORE_KEYCHAIN
}

// dpopKeychainProbe is an account no login has: a file name without a name before .json
const dpopKeychainProbe = ".probe"

func (keychainKeyStore) available() error {
	if _, err := keyring.Get(dpopKeychainService, dpopKeychainProbe); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	return nil
}

func (keychainKeyStore) save(account, key string, token *AccessToken) error {
	if err := keyring.Set(dpopKeychainService, account, key); err != nil {
		return err
	}
	token.DpopKey = ""
	return nil
}

func (keychainKeyStore) load(account string, _ *AccessToken) (string, error) {
	key, err := keyring.Get(dpopKeychainService, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", errors.New("it is not in the keychain")
	}
	return key, err
}

func (keychainKeyStore) remove(account string) error {
	if err := keyring.Delete(dpopKeychainService, account); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	return nil
}

type fileKeyStore struct{}

func (fileKeyStore) name() string {
	return DPOP_KEY_STORE_FILE
}

func (fileKeyStore) available() error {
	return nil
}

func (fileKeyStore) save(_, key string, token *AccessToken) error {
	token.DpopKey = key
	return nil
}

func (fileKeyStore) load(_ string, token *AccessToken) (string, error) {
	if token.DpopKey == "" {
		return "", errors.New("it is not in the token file")
	}
	return token.DpopKey, nil
}

func (fileKeyStore) remove(string) error {
	return nil
}

func dpopKeyStoreNamed(name string) (dpopKeyStore, error) {
	switch name {
	case DPOP_KEY_STORE_KEYCHAIN:
		return keychainKeyStore{}, nil
	case DPOP_KEY_STORE_FILE:
		return fileKeyStore{}, nil
	}
	return nil, fmt.Errorf("unknown DPoP key store '%s', it is '%s' or '%s'", name, DPOP_KEY_STORE_KEYCHAIN, DPOP_KEY_STORE_FILE)
}

// operatingSystem is the one the CLI runs on, swapped in tests
var operatingSystem = runtime.GOOS

// dpopKeyStores are the stores to try for a new login, in order. A store named with DPOP_KEY_STORE_ENV_VAR is
// the only one: failing to use it is an error. By default the key goes to the Keychain on macOS, or else to
// the token file, which is where it goes everywhere else, e.g. in a container
func dpopKeyStores() ([]dpopKeyStore, error) {
	if chosen := strings.ToLower(strings.TrimSpace(os.Getenv(DPOP_KEY_STORE_ENV_VAR))); chosen != "" {
		store, err := dpopKeyStoreNamed(chosen)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", DPOP_KEY_STORE_ENV_VAR, err)
		}
		return []dpopKeyStore{store}, nil
	}
	if operatingSystem == "darwin" {
		return []dpopKeyStore{keychainKeyStore{}, fileKeyStore{}}, nil
	}
	return []dpopKeyStore{fileKeyStore{}}, nil
}

// CheckDpopKeyStore tells whether there is a store to keep the key in, before a login is made that could not be
// kept: DPOP_KEY_STORE_ENV_VAR names a store, and a store that is the only one to try can be used
func CheckDpopKeyStore() error {
	stores, err := dpopKeyStores()
	if err != nil {
		return err
	}
	if len(stores) == 1 {
		if err := stores[0].available(); err != nil {
			return fmt.Errorf("the %s cannot be used to keep the DPoP key: %v", dpopKeyStoreLabel(stores[0].name()), err)
		}
	}
	return nil
}

// dpopAccount names the key of the login kept in the token file, in a store outside the file
func dpopAccount(tokenPath string) string {
	return strings.TrimSuffix(filepath.Base(tokenPath), ".json")
}

// storeDpopKey puts the key of a new login in its store and names the store in the token
func storeDpopKey(tokenPath string, token *AccessToken) error {
	key, err := token.dpop.Pem()
	if err != nil {
		return err
	}
	stores, err := dpopKeyStores()
	if err != nil {
		return err
	}
	for i, store := range stores {
		if err = store.save(dpopAccount(tokenPath), key, token); err == nil {
			token.DpopKeyStore = store.name()
			return nil
		}
		if i < len(stores)-1 {
			fmt.Fprintf(os.Stderr, "Could not keep the DPoP key in the %s (%v). Keeping it in the %s instead.\n",
				dpopKeyStoreLabel(store.name()), err, dpopKeyStoreLabel(stores[i+1].name()))
		}
	}
	return fmt.Errorf("could not keep the DPoP key in the %s: %v", dpopKeyStoreLabel(stores[len(stores)-1].name()), err)
}

func dpopKeyStoreLabel(name string) string {
	if name == DPOP_KEY_STORE_KEYCHAIN {
		return "keychain"
	}
	return "token file"
}

// loadDpopKey reads the key of a DPoP login from the store the token names
func loadDpopKey(tokenPath string, token *AccessToken) (*DpopKey, error) {
	store, err := dpopKeyStoreNamed(token.DpopKeyStore)
	if err != nil {
		return nil, err
	}
	text, err := store.load(dpopAccount(tokenPath), token)
	if err != nil {
		return nil, err
	}
	return ParseDpopKey(text)
}

// forgetDpopKey removes the key of the login in the token file from a store outside the file, unless the login
// that takes its place keeps its key there under the same name. It is best effort: the key is of no use
// without the login
func forgetDpopKey(tokenPath string, replacement *AccessToken) {
	old := readTokenQuietly(tokenPath)
	if old == nil || old.DpopKeyStore == "" || old.DpopKeyStore == DPOP_KEY_STORE_FILE {
		return
	}
	if replacement != nil && replacement.DpopKeyStore == old.DpopKeyStore {
		return
	}
	if store, err := dpopKeyStoreNamed(old.DpopKeyStore); err == nil {
		if err := store.remove(dpopAccount(tokenPath)); err != nil {
			fmt.Fprintf(os.Stderr, "Could not remove the DPoP key of the login from the %s: %v\n", dpopKeyStoreLabel(store.name()), err)
		}
	}
}
