package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/aiden0rchad/oonfeewrt/internal/processlock"
	"github.com/aiden0rchad/oonfeewrt/internal/restoreswap"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// RevokeAllAPITokens removes every API token from a stopped controller's
// database and turns MQTT publishing, Home Assistant discovery and the
// AdGuard Home history schedule off, and says what it did. It is the
// supported step after putting a filesystem copy back, which would otherwise
// make every token that existed when the copy was taken, including ones
// revoked since, work again, start publishing to the broker the copy was
// publishing to, and start polling AdGuard Home with the copy's credentials.
//
// It holds the data directory's process lock, so it refuses while the
// controller runs, and it refuses while a controller restore is pending,
// because that restore replaces the database at the next start anyway. It
// needs no passphrase: it touches only the token table, the MQTT and AdGuard
// Home history on/off flags and the audit history.
func RevokeAllAPITokens(ctx context.Context, cfg Config) (store.OfflineRecovery, error) {
	if err := cfg.Validate(); err != nil {
		return store.OfflineRecovery{}, err
	}
	lock, err := processlock.Acquire(cfg.DataDir)
	if err != nil {
		return store.OfflineRecovery{}, fmt.Errorf("daemon: exclusive controller access (stop the controller first): %w", err)
	}
	defer lock.Close()
	pending, err := restoreswap.HasPending(cfg.DataDir)
	if err != nil {
		return store.OfflineRecovery{}, fmt.Errorf("daemon: inspect pending controller restore: %w", err)
	}
	if pending {
		return store.OfflineRecovery{}, errors.New("daemon: a controller restore is pending; start the controller once to finish it, then stop it and run this again")
	}
	return store.RevokeAllAPITokensOffline(ctx, driverName, cfg.DBPath())
}
