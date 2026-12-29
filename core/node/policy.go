package node

import (
	"slices"

	"github.com/tailcat-easy/tailcat-easy/core/store"
)

// PeerPolicyPatch leaves omitted permissions unchanged.
type PeerPolicyPatch struct {
	Enabled            *bool     `json:"enabled"`
	AllowAllServices   *bool     `json:"allow_all_services"`
	AllowedPorts       *[]uint16 `json:"allowed_ports"`
	AllowExitNode      *bool     `json:"allow_exit_node"`
	AllowExitLAN       *bool     `json:"allow_exit_lan"`
	AllowRemoteControl *bool     `json:"allow_remote_control"`
}

// UpdatePeerPolicy persists a partial update and disconnects suspended peers.
func (n *Node) UpdatePeerPolicy(id string, req PeerPolicyPatch) (*store.Peer, error) {
	if req.AllowedPorts != nil {
		if err := store.ValidatePorts(*req.AllowedPorts); err != nil {
			return nil, err
		}
	}
	peer, err := n.Store().UpdatePeerPolicy(id, func(p *store.PeerPolicy) {
		if req.Enabled != nil {
			p.Enabled = *req.Enabled
			p.AllowInbound = *req.Enabled
		}
		if req.AllowAllServices != nil {
			p.AllowAllServices = *req.AllowAllServices
		}
		if req.AllowedPorts != nil {
			p.AllowedPorts = slices.Clone(*req.AllowedPorts)
		}
		if req.AllowExitNode != nil {
			p.AllowExitNode = *req.AllowExitNode
		}
		if req.AllowExitLAN != nil {
			p.AllowExitLAN = *req.AllowExitLAN
		}
		if req.AllowRemoteControl != nil {
			p.AllowRemoteControl = *req.AllowRemoteControl
		}
	})
	if err != nil {
		return nil, err
	}
	if !peer.Policy.Enabled {
		_, _ = n.Server().DisconnectPeer(peer.NodePublicKey)
		n.Clients().ClosePeer(peer.NodePublicKey)
		n.stopExitTUNForPeer(peer.NodePublicKey)
	} else {
		n.Server().EnforcePolicy()
	}
	return peer, nil
}
