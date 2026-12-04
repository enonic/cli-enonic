package common

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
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

// the service the keys are filed under in the credential store; the account is the login's DpopKeyId
const dpopKeychainService = "enonic-cli-dpop"

// dpopKeyStore keeps the private key of a login
type dpopKeyStore interface {
	name() string
	// available tells why the store cannot be used, or nil if it can
	available() error
	// save keeps the key and notes in the token where: a store outside the token file files it under an id of
	// its own for this login, the token's DpopKeyId
	save(tokenPath, key string, token *AccessToken) error
	load(token *AccessToken) (string, error)
	// remove forgets the key of the token's login, if the store keeps it outside the token file
	remove(token *AccessToken) error
}

type keychainKeyStore struct{}

func (keychainKeyStore) name() string {
	return DPOP_KEY_STORE_KEYCHAIN
}

// dpopKeychainProbe is the account of the entry that is written to see that the keychain takes one. No login
// has it: an id starts with the name of the login's token file. Each command has its own, so two that check at
// once do not remove each other's
func dpopKeychainProbe() string {
	return ".probe." + strconv.Itoa(os.Getpid())
}

// available writes an entry, reads it back and removes it: a keychain can be there to read and still take no
// entry, and a login is not started before its key has a place to go
func (keychainKeyStore) available() error {
	probe := dpopKeychainProbe()
	if err := keyring.Set(dpopKeychainService, probe, "probe"); err != nil {
		return err
	}
	_, err := keyring.Get(dpopKeychainService, probe)
	if removeErr := keyring.Delete(dpopKeychainService, probe); err == nil && removeErr != nil && !errors.Is(removeErr, keyring.ErrNotFound) {
		err = removeErr
	}
	return err
}

func (keychainKeyStore) save(tokenPath, key string, token *AccessToken) error {
	id, err := newDpopKeyId(tokenPath)
	if err != nil {
		return err
	}
	if err := keyring.Set(dpopKeychainService, id, key); err != nil {
		return err
	}
	token.DpopKeyId = id
	token.DpopKey = ""
	return nil
}

func (keychainKeyStore) load(token *AccessToken) (string, error) {
	if token.DpopKeyId == "" {
		return "", errors.New("the login does not say which key in the keychain is its own")
	}
	key, err := keyring.Get(dpopKeychainService, token.DpopKeyId)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", errors.New("it is not in the keychain")
	}
	return key, err
}

func (keychainKeyStore) remove(token *AccessToken) error {
	if token.DpopKeyId == "" {
		return nil
	}
	if err := keyring.Delete(dpopKeychainService, token.DpopKeyId); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	return nil
}

// newDpopKeyId is the id a key is filed under outside the token file: the name of the login's token file, to
// tell the entries apart by eye, and random characters that make it the id of this login alone. Logins of the
// same name in different CLI homes, and a login and the one that replaces it, each have their own
func newDpopKeyId(tokenPath string) (string, error) {
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return strings.TrimSuffix(filepath.Base(tokenPath), ".json") + "." + hex.EncodeToString(random), nil
}

type fileKeyStore struct{}

func (fileKeyStore) name() string {
	return DPOP_KEY_STORE_FILE
}

func (fileKeyStore) available() error {
	return nil
}

func (fileKeyStore) save(_, key string, token *AccessToken) error {
	token.DpopKeyId = ""
	token.DpopKey = key
	return nil
}

func (fileKeyStore) load(token *AccessToken) (string, error) {
	if token.DpopKey == "" {
		return "", errors.New("it is not in the token file")
	}
	return token.DpopKey, nil
}

func (fileKeyStore) remove(*AccessToken) error {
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

// storeDpopKey puts the key of a new login in its store and names the store, and the key's id in it, in the token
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
		if err = store.save(tokenPath, key, token); err == nil {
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
func loadDpopKey(token *AccessToken) (*DpopKey, error) {
	store, err := dpopKeyStoreNamed(token.DpopKeyStore)
	if err != nil {
		return nil, err
	}
	text, err := store.load(token)
	if err != nil {
		return nil, err
	}
	return ParseDpopKey(text)
}

// forgetDpopKey removes the key of the login from a store outside its token file. It is for a login that is
// gone: its token file was removed or replaced, or was never written. It is best effort: the key is of no use
// without the login
func forgetDpopKey(token *AccessToken) {
	if token == nil || token.DpopKeyStore == "" {
		return
	}
	if store, err := dpopKeyStoreNamed(token.DpopKeyStore); err == nil {
		if err := store.remove(token); err != nil {
			fmt.Fprintf(os.Stderr, "Could not remove the DPoP key of the login from the %s: %v\n", dpopKeyStoreLabel(store.name()), err)
		}
	}
}

// sameDpopKey tells whether the two logins keep one and the same key outside their token files
func sameDpopKey(a, b *AccessToken) bool {
	return a.DpopKeyId != "" && a.DpopKeyId == b.DpopKeyId && a.DpopKeyStore == b.DpopKeyStore
}
