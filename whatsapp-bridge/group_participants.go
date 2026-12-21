package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// Group participants, fetched live from WhatsApp through /api/group/participants.
//
// messages.db keeps no member list (only senders seen in messages), so this
// asks the server via GetGroupInfo, the same call groupStarSender uses. Names
// come from whatsmeow's contact store: the address-book name when the phone
// synced one, otherwise the participant's push name.

type GroupParticipantsRequest struct {
	GroupJID string `json:"group_jid"`
}

type GroupParticipant struct {
	JID         string `json:"jid"`
	PhoneNumber string `json:"phone_number,omitempty"`
	LID         string `json:"lid,omitempty"`
	Name        string `json:"name,omitempty"`
	// RedactedPhone is the masked number ("+1∙∙∙∙∙∙∙∙80") WhatsApp shows for
	// a member whose phone number this account may not see.
	RedactedPhone string `json:"redacted_phone,omitempty"`
	IsAdmin       bool   `json:"is_admin"`
	IsSuperAdmin  bool   `json:"is_super_admin"`
}

type GroupParticipantsResponse struct {
	Success          bool               `json:"success"`
	Message          string             `json:"message,omitempty"`
	GroupJID         string             `json:"group_jid,omitempty"`
	Name             string             `json:"name,omitempty"`
	ParticipantCount int                `json:"participant_count"`
	Participants     []GroupParticipant `json:"participants"`
}

// contactGetter and pnForLIDGetter are the slices of whatsmeow's device store
// the response needs, narrowed so tests can fake them.
type contactGetter interface {
	GetContact(ctx context.Context, user types.JID) (types.ContactInfo, error)
}

type pnForLIDGetter interface {
	GetPNForLID(ctx context.Context, lid types.JID) (types.JID, error)
}

var errNotGroupJID = errors.New("group_jid must be a group JID ending in @g.us")

// parseGroupJID accepts a full group JID or its bare id.
func parseGroupJID(raw string) (types.JID, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return types.JID{}, errNotGroupJID
	}
	if !strings.Contains(raw, "@") {
		raw += "@" + types.GroupServer
	}
	jid, err := types.ParseJID(raw)
	if err != nil || jid.Server != types.GroupServer || jid.User == "" {
		return types.JID{}, errNotGroupJID
	}
	return jid, nil
}

// buildGroupParticipants turns a GroupInfo into the API response. A group may
// address a member by LID or by phone number; both are reported when known.
func buildGroupParticipants(ctx context.Context, info *types.GroupInfo, contacts contactGetter, lids pnForLIDGetter) GroupParticipantsResponse {
	participants := make([]GroupParticipant, 0, len(info.Participants))
	for _, p := range info.Participants {
		jid := p.JID.ToNonAD()
		pn, lid := p.PhoneNumber.ToNonAD(), p.LID.ToNonAD()
		switch jid.Server {
		case types.DefaultUserServer:
			if pn.IsEmpty() {
				pn = jid
			}
		case types.HiddenUserServer:
			if lid.IsEmpty() {
				lid = jid
			}
		}
		if pn.IsEmpty() && !lid.IsEmpty() && lids != nil {
			if resolved, err := lids.GetPNForLID(ctx, lid); err == nil && !resolved.IsEmpty() {
				pn = resolved.ToNonAD()
			}
		}
		participant := GroupParticipant{
			JID:          jid.String(),
			IsAdmin:      p.IsAdmin || p.IsSuperAdmin,
			IsSuperAdmin: p.IsSuperAdmin,
		}
		participant.Name, participant.RedactedPhone = participantName(ctx, contacts, pn, lid)
		if participant.RedactedPhone == "" {
			participant.RedactedPhone = strings.TrimSpace(p.DisplayName)
		}
		if !pn.IsEmpty() {
			participant.PhoneNumber = pn.User
		}
		if !lid.IsEmpty() {
			participant.LID = lid.String()
		}
		participants = append(participants, participant)
	}
	return GroupParticipantsResponse{
		Success:          true,
		GroupJID:         info.JID.String(),
		Name:             info.Name,
		ParticipantCount: len(participants),
		Participants:     participants,
	}
}

// participantName prefers the address-book name, then the push name, looking
// up the phone JID first (where contact sync stores names) and then the LID.
// It also returns the first redacted phone the contact store holds.
func participantName(ctx context.Context, contacts contactGetter, jids ...types.JID) (name, redactedPhone string) {
	if contacts == nil {
		return "", ""
	}
	for _, jid := range jids {
		if jid.IsEmpty() {
			continue
		}
		c, err := contacts.GetContact(ctx, jid)
		if err != nil || !c.Found {
			continue
		}
		if redactedPhone == "" {
			redactedPhone = strings.TrimSpace(c.RedactedPhone)
		}
		for _, candidate := range []string{c.FullName, c.PushName, c.FirstName, c.BusinessName} {
			if candidate = strings.TrimSpace(candidate); candidate != "" {
				return candidate, redactedPhone
			}
		}
	}
	return "", redactedPhone
}

// groupInfoErrorStatus maps GetGroupInfo failures to HTTP statuses.
func groupInfoErrorStatus(err error) int {
	switch {
	case errors.Is(err, whatsmeow.ErrGroupNotFound):
		return http.StatusNotFound
	case errors.Is(err, whatsmeow.ErrNotInGroup):
		return http.StatusForbidden
	default:
		return http.StatusBadGateway
	}
}

func registerGroupParticipantsEndpoint(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc, client *whatsmeow.Client) {
	mux.HandleFunc("/api/group/participants", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req GroupParticipantsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, fmt.Sprintf("Invalid JSON body: %v", err), http.StatusBadRequest)
			return
		}
		group, err := parseGroupJID(req.GroupJID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if !client.IsConnected() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(GroupParticipantsResponse{
				Message: "WhatsApp client is not connected. Please wait for reconnection.",
			})
			return
		}
		if client.Store == nil || client.Store.ID == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(GroupParticipantsResponse{Message: "Client is not paired"})
			return
		}
		info, err := client.GetGroupInfo(r.Context(), group)
		if err != nil {
			w.WriteHeader(groupInfoErrorStatus(err))
			_ = json.NewEncoder(w).Encode(GroupParticipantsResponse{
				Message: fmt.Sprintf("failed to get group info for %s: %v", group, err),
			})
			return
		}
		_ = json.NewEncoder(w).Encode(buildGroupParticipants(r.Context(), info, client.Store.Contacts, client.Store.LIDs))
	}))
}
