package gossip

import (
	"time"

	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// Peer score thresholds. A peer that forwarded three invalid messages
// (score -90) no longer exchanges gossip with the node, one that forwarded
// four (-160) gets none of its publications, and one that forwarded five
// (-250) is ignored altogether until its score decays.
const (
	gossipThreshold    = -50
	publishThreshold   = -100
	graylistThreshold  = -200
	invalidMessageCost = -10
)

// peerScoreParams are conservative GossipSub v1.1 score parameters: the
// score is driven by invalid messages (P4), which are squared and decay
// within an hour. Verdicts are sparse, so a peer is never penalized for
// delivering few messages (P3, P3b off); rewards for time in the mesh and
// first deliveries are small and capped. Peers sharing an IP address are
// penalized beyond perAddress, the connections the operator allows it, and
// never below 10.
func peerScoreParams(perAddress int) *pubsub.PeerScoreParams {
	return &pubsub.PeerScoreParams{
		Topics: map[string]*pubsub.TopicScoreParams{
			obieproto.Topic: {
				SkipAtomicValidation: true, // leaves P3 and P3b at zero, i.e. off
				TopicWeight:          1,

				TimeInMeshWeight:  0.01,
				TimeInMeshQuantum: time.Second,
				TimeInMeshCap:     300,

				FirstMessageDeliveriesWeight: 1,
				FirstMessageDeliveriesDecay:  pubsub.ScoreParameterDecay(time.Hour),
				FirstMessageDeliveriesCap:    5,

				InvalidMessageDeliveriesWeight: invalidMessageCost,
				InvalidMessageDeliveriesDecay:  pubsub.ScoreParameterDecay(time.Hour),
			},
		},
		TopicScoreCap: 10,

		AppSpecificScore:  func(peer.ID) float64 { return 0 },
		AppSpecificWeight: 1,

		IPColocationFactorWeight:    -1,
		IPColocationFactorThreshold: max(10, perAddress),

		BehaviourPenaltyWeight:    -1,
		BehaviourPenaltyThreshold: 6,
		BehaviourPenaltyDecay:     pubsub.ScoreParameterDecay(10 * time.Minute),

		DecayInterval: pubsub.DefaultDecayInterval,
		DecayToZero:   pubsub.DefaultDecayToZero,
		RetainScore:   time.Hour,
	}
}

// meshParams returns the GossipSub mesh parameters of a node that passes
// every event on to up to relayPeers peers at once. GossipSub's defaults
// keep 5 to 12 of the peers in the mesh; the others learn of an event only
// from the gossip of three heartbeats, each sent to a quarter of them, so a
// hub whose peers have no other neighbors loses events. With more
// relayPeers, the node takes every peer into its mesh up to that number
// (ADR 0055).
func meshParams(relayPeers int) pubsub.GossipSubParams {
	p := pubsub.DefaultGossipSubParams()
	if relayPeers > p.Dhi {
		p.D, p.Dlo, p.Dhi = relayPeers, relayPeers, relayPeers
	}
	return p
}

func peerScoreThresholds() *pubsub.PeerScoreThresholds {
	return &pubsub.PeerScoreThresholds{
		GossipThreshold:   gossipThreshold,
		PublishThreshold:  publishThreshold,
		GraylistThreshold: graylistThreshold,
		// Peer exchange is not used: peers come from mesh.bootstrap only.
		AcceptPXThreshold:           100,
		OpportunisticGraftThreshold: 3,
	}
}
