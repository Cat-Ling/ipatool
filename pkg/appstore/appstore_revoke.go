package appstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/byteness/keyring"
)

func (t *appstore) Revoke() error {
	unlock, err := t.lockAuthState(context.Background())
	if err != nil {
		return err
	}
	defer unlock()

	accountErr := t.keychain.Remove("account")
	if accountErr != nil {
		accountErr = fmt.Errorf("failed to remove account from keychain: %w", accountErr)
	}

	t.resetStoreAMDSessionLocked()
	t.anisetteState = nil
	t.kbsyncCache = kbsyncCacheEntry{}

	cacheErr := t.removeOptionalKeychainKey(kbsyncCacheKey, "kbsync cache")
	tfSessionErr := t.removeOptionalKeychainKey(testFlightSessionKeychainKey, "TestFlight session")
	tfAccountErr := t.removeOptionalKeychainKey(accountAnisetteKeychainKey, "account authentication state")

	return errors.Join(accountErr, cacheErr, tfSessionErr, tfAccountErr)
}

func (t *appstore) removeOptionalKeychainKey(key, label string) error {
	err := t.keychain.Remove(key)
	if errors.Is(err, keyring.ErrKeyNotFound) || errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("failed to remove %s from keychain: %w", label, err)
	}

	return nil
}
