package ingest

import (
	"context"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/viruslox/vlx_pathflow/internal/db"
)

type peersFile struct {
	Peers []rawPeer `yaml:"peers"`
}

type rawPeer struct {
	Slot        int    `yaml:"slot"`
	Name        string `yaml:"name"`
	ClientTunIP string `yaml:"client_tun_ip"`
}

// FleetPeer represents a resolved VLX FrameFlow MLVPN peer entry.
type FleetPeer struct {
	Slot        int    `json:"slot"`
	Slug        string `json:"slug"`
	ClientTunIP string `json:"client_tun_ip"`
}

// FleetSyncResult summarizes the outcome of syncing FrameFlow peers.yaml into SQLite.
type FleetSyncResult struct {
	Total   int      `json:"total"`
	Created int      `json:"created"`
	Updated int      `json:"updated"`
	Slugs   []string `json:"slugs"`
}

// ParseFrameFlowPeers reads a FrameFlow Server peers.yaml registry and deterministically
// derives client_tun_ip (10.1.<10+slot>.2) whenever not explicitly overridden,
// matching VLX_FrameFlow's canonical slot derivation rule.
func ParseFrameFlowPeers(path string) ([]FleetPeer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read FrameFlow peers file %s: %w", path, err)
	}

	var pf peersFile
	if err := yaml.Unmarshal(data, &pf); err != nil {
		return nil, fmt.Errorf("parse FrameFlow peers file %s: %w", path, err)
	}

	out := make([]FleetPeer, 0, len(pf.Peers))
	seen := make(map[string]struct{}, len(pf.Peers))
	for _, p := range pf.Peers {
		slug := strings.TrimSpace(p.Name)
		if slug == "" {
			continue
		}
		if err := db.ValidateSlug(slug); err != nil {
			return nil, fmt.Errorf("invalid peer name %q in %s: %w", slug, path, err)
		}
		if _, dup := seen[slug]; dup {
			continue
		}
		seen[slug] = struct{}{}

		clientIP := strings.TrimSpace(p.ClientTunIP)
		if clientIP == "" {
			if p.Slot < 0 || p.Slot > 240 {
				return nil, fmt.Errorf("invalid slot %d for peer %q in %s", p.Slot, slug, path)
			}
			clientIP = fmt.Sprintf("10.1.%d.2", 10+p.Slot)
		}

		out = append(out, FleetPeer{
			Slot:        p.Slot,
			Slug:        slug,
			ClientTunIP: clientIP,
		})
	}
	return out, nil
}

// SyncFleetPeers reads FrameFlow's peers.yaml and upserts every fleet device into SQLite
// without overwriting operator-managed stealth/include_in_all/color settings.
func SyncFleetPeers(ctx context.Context, store *db.Store, peersPath string) (*FleetSyncResult, error) {
	peers, err := ParseFrameFlowPeers(peersPath)
	if err != nil {
		return nil, err
	}

	res := &FleetSyncResult{
		Total: len(peers),
		Slugs: make([]string, 0, len(peers)),
	}
	for _, peer := range peers {
		prev, prevErr := store.GetDeviceBySlug(ctx, peer.Slug)
		_, created, err := store.UpsertFleetDevice(ctx, peer.Slug, peer.Slug, peer.ClientTunIP)
		if err != nil {
			return nil, fmt.Errorf("upsert fleet peer %q: %w", peer.Slug, err)
		}
		if created {
			res.Created++
		} else if prevErr == nil && (prev.MLVPNIP != peer.ClientTunIP || prev.Kind != db.DeviceKindFrameFlow) {
			res.Updated++
		}
		res.Slugs = append(res.Slugs, peer.Slug)
	}
	return res, nil
}
