package daemon

import (
	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/mesh"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// outgoing tells what waits to be sent to the peers.
type outgoing struct {
	store *store.DB
	mesh  *mesh.Mesh
}

func (o outgoing) Status() admin.OutgoingStatus {
	n := o.store.Outgoing()
	_, wait := o.mesh.Backlog(false)
	return admin.OutgoingStatus{Withdrawals: n.Withdrawals, Reports: n.Reports, Seconds: wait.Seconds(), Peers: o.mesh.TopicPeers()}
}

func (o outgoing) Events(withdrawals bool, limit int) ([]*obieproto.Event, error) {
	return o.store.WaitingEvents(withdrawals, limit)
}
