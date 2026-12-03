package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/log"
)

// identityMarkerFile records which plugin identity owns a data directory.
const identityMarkerFile = "identity"

// pluginDataDir returns the root of a plugin's private persistent data.
func pluginDataDir(pluginID string) string {
	return filepath.Join(conf.Server().DataFolder.String(), "plugins", pluginID)
}

// pluginIdentity derives the identity owning a plugin's data from its manifest.
// Version is excluded so an in-place upgrade keeps its state.
func pluginIdentity(m *Manifest) string {
	sum := sha256.Sum256([]byte(m.Name + "\x00" + m.Author))
	return hex.EncodeToString(sum[:])
}

// needsDataDir reports whether the plugin can create persistent data.
func needsDataDir(m *Manifest) bool {
	p := m.Permissions
	return p != nil && (p.Kvstore != nil || p.Taskqueue != nil || p.Storage != nil)
}

// preparePluginDataDir makes the plugin's data directory safe to use: data left
// by a different identity is reset, same-identity data (or data written before
// identity tracking existed) is kept. A failure fails the load, so a plugin
// never reads another plugin's data.
func preparePluginDataDir(ctx context.Context, pluginID string, manifest *Manifest) error {
	dir := pluginDataDir(pluginID)
	identity := pluginIdentity(manifest)

	current, err := os.ReadFile(filepath.Join(dir, identityMarkerFile))
	switch {
	case err == nil && string(current) == identity:
		return nil
	case err == nil:
		log.Warn(ctx, "Resetting plugin data owned by a different plugin", "plugin", pluginID)
		if err := removePluginData(ctx, pluginID); err != nil {
			return fmt.Errorf("resetting data of the previous owner: %w", err)
		}
	case errors.Is(err, fs.ErrNotExist):
		// Fresh install, or data written before identity tracking: adopt it.
	default:
		return fmt.Errorf("reading plugin identity marker: %w", err)
	}

	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("creating plugin data directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, identityMarkerFile), []byte(identity), 0600); err != nil {
		return fmt.Errorf("writing plugin identity marker: %w", err)
	}
	return nil
}

// removePluginData deletes a plugin's private data. The directory is renamed
// aside first, so the data is unreachable at the plugin's path even if the
// delete fails or is interrupted; a leftover trash directory is inert.
func removePluginData(ctx context.Context, pluginID string) error {
	if !validPluginID(pluginID) {
		return fmt.Errorf("invalid plugin ID %q", pluginID)
	}
	dir := pluginDataDir(pluginID)
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("checking plugin data directory: %w", err)
	}
	trash := filepath.Join(filepath.Dir(dir),
		"."+pluginID+".deleted-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if err := os.Rename(dir, trash); err != nil {
		return fmt.Errorf("quarantining plugin data: %w", err)
	}
	if err := os.RemoveAll(trash); err != nil {
		log.Warn(ctx, "Plugin data quarantined but not fully deleted", "plugin", pluginID, "path", trash, err)
	}
	return nil
}
