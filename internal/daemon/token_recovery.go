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
// database and returns how many it removed. It is the supported step after
// putting a filesystem copy back, which would otherwise make every token that
// existed when the copy was taken, including ones revoked since, work again.
//
// It holds the data directory's process lock, so it refuses while the
// controller runs, and it refuses while a controller restore is pending,
// because that restore replaces the database at the next start anyway. It
// needs no passphrase: it touches only the token table and the audit history.
func RevokeAllAPITokens(ctx context.Context, cfg Config) (int, error) {
	if err := cfg.Validate(); err != nil {
		return 0, err
	}
	lock, err := processlock.Acquire(cfg.DataDir)
	if err != nil {
		return 0, fmt.Errorf("daemon: exclusive controller access (stop the controller first): %w", err)
	}
	defer lock.Close()
	pending, err := restoreswap.HasPending(cfg.DataDir)
	if err != nil {
		return 0, fmt.Errorf("daemon: inspect pending controller restore: %w", err)
	}
	if pending {
		return 0, errors.New("daemon: a controller restore is pending; start the controller once to finish it, then stop it and run this again")
	}
	return store.RevokeAllAPITokensOffline(ctx, driverName, cfg.DBPath())
}
