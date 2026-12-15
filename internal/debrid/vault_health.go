package debrid

import (
	"context"
	"errors"
	"io"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/vault"
)

func init() {
	store.RegisterAfter("debrid", "vault")
	// An account with a completed cache check is existing positive evidence.
	// A pending account item is incomplete. An absent item alone is inconclusive.
	store.Register("debrid", 9, `
CREATE INDEX debrid_torrents_vault_health ON debrid_torrents(info_hash, cached DESC, checked_at DESC) WHERE checked_at>0;
UPDATE vault_releases SET health=CASE WHEN EXISTS (
 SELECT 1 FROM debrid_torrents WHERE info_hash=substr(vault_releases.key,4) AND cached=1 AND checked_at>0
) THEN 1 ELSE 3 END,
health_at=(SELECT MAX(checked_at) FROM debrid_torrents WHERE info_hash=substr(vault_releases.key,4)
 AND checked_at>0 AND (cached=1 OR torrent_id<>''))
WHERE kind='torrent' AND dead=0 AND health=0 AND EXISTS (
 SELECT 1 FROM debrid_torrents WHERE info_hash=substr(vault_releases.key,4)
 AND checked_at>0 AND (cached=1 OR torrent_id<>'')
);
`)
}

func (s *Service) recordVaultCheck(ctx context.Context, p Payload, ok bool, err error) {
	if s.vault == nil || p.InfoHash == "" {
		return
	}
	var health vault.Health
	switch {
	case ok && err == nil:
		health = vault.HealthOK
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		health = vault.HealthIncomplete
	case errors.Is(err, core.ErrReleaseRejected), errors.Is(err, ErrBlockedFile):
		health = vault.HealthFailed
	default:
		return
	}
	write := func(ctx context.Context) {
		_ = s.vault.MarkHealth(ctx, vault.TorrentKey(p.InfoHash), health)
	}
	// Update an existing descriptor even if this release loses selection.
	// The staged copy also covers a descriptor that is saved later.
	StagePlayVault(ctx, p.InfoHash, "health", write)
	write(ctx)
}
