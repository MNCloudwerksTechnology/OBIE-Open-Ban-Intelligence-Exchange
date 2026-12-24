package daemon

import (
	"fmt"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/external"
	"github.com/MNCloudwerksTechnology/obie/internal/identity"
	"github.com/MNCloudwerksTechnology/obie/internal/logging"
	"github.com/MNCloudwerksTechnology/obie/internal/mesh"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

// externalGroup is the node's group of external peers: a second host with
// its own topic, and the exchange that alone passes events between it and
// the mesh (ADR 0056). A nil *externalGroup is a node without one.
type externalGroup struct {
	mesh     *mesh.Mesh
	exchange *external.Exchange
}

// newExternalGroup returns the group cfg configures, nil for none. opts are
// those of the node's own mesh.
func newExternalGroup(cfg *config.Config, id identity.Identity, db *store.DB, opts mesh.Options, logs *logging.Factory) (*externalGroup, error) {
	if !cfg.External.Enabled() {
		return nil, nil
	}
	exchange := external.New(external.Options{Ledger: db, Policy: external.PolicyOf(cfg), RateLimit: cfg.Mesh.RateLimit,
		SendLimit: cfg.Mesh.SendLimit}, logs.Logger(external.Name))
	peering := externalPeering(cfg)
	opts.Listen, opts.Bootstrap, opts.Trust, opts.Membership = cfg.External.Listen, peering.Bootstrap, peering.Trust, peering.Membership
	opts.Excluded, opts.TracePath, opts.Silent = nil, "", false
	opts.External = true
	opts.Takes, opts.AdmitsEvent, opts.Stored = exchange.Imports, exchange.WithdrawsImported, exchange.FromPeers
	m, err := mesh.New(id, opts, logs.Logger(mesh.ExternalName))
	if err != nil {
		return nil, fmt.Errorf("external peers: %w", err)
	}
	return &externalGroup{mesh: m, exchange: exchange}, nil
}

// externalPeering returns what cfg says about the external peers: they are
// the only ones admitted.
func externalPeering(cfg *config.Config) mesh.Peering {
	p := mesh.Peering{Bootstrap: cfg.External.Dialed(), Membership: config.MembershipClosed,
		Trust: config.Trust{DefaultWeight: cfg.Trust.DefaultWeight}}
	listed := map[string]bool{}
	for _, id := range cfg.External.PeerIDs() {
		listed[id] = true
	}
	for _, pub := range cfg.Trust.Publishers {
		if listed[pub.PeerID] {
			pub.External = false // that bars it from the mesh, not from here
			p.Trust.Publishers = append(p.Trust.Publishers, pub)
		}
	}
	return p
}

func (g *externalGroup) setPolicy(cfg *config.Config) {
	if g != nil {
		g.exchange.SetPolicy(external.PolicyOf(cfg))
	}
}

func (g *externalGroup) setPeers(cfg *config.Config) error {
	if g == nil {
		return nil
	}
	return g.mesh.SetPeers(externalPeering(cfg))
}

func (g *externalGroup) listenAddrs() []string {
	if g == nil {
		return nil
	}
	return multiaddrStrings(g.mesh.ListenAddrs())
}

// peerResponses lists the connected external peers.
func (g *externalGroup) peerResponses() []admin.PeerResponse {
	if g == nil {
		return nil
	}
	out := peerResponses(g.mesh.Peers())
	for i := range out {
		out[i].External = true
	}
	return out
}

func (g *externalGroup) refused() mesh.Refused {
	if g == nil {
		return mesh.Refused{}
	}
	return g.mesh.Refused()
}

func (g *externalGroup) knownPeers() []mesh.KnownPeer {
	if g == nil {
		return nil
	}
	return g.mesh.KnownPeers()
}
