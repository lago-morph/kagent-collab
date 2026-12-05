package mcp

import (
	"context"
	"encoding/json"
	"maps"
	"strings"

	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/reconciler"
)

// The core tools (mcp-layer.md "Tools").
const (
	ToolWhoami = "collab_whoami"
	ToolList   = "collab_list"
)

const (
	descWhoami = "Who am I, and which collab modes are on? Returns your session ID, your Agent " +
		"(namespace, name, uid, labels), your short_id (the last 8 hex characters of your session ID) " +
		"and the policy mode of each collab primitive."
	descList = "What can I use? Lists the collab objects you can use, other than your own Agent, with " +
		"their description and the verbs you hold on each. Optional kind: Agent, Channel, KVStore or " +
		"ObjectStore; default all kinds."

	schemaWhoami = `{"type":"object","properties":{},"additionalProperties":false}`
	schemaList   = `{"type":"object","properties":{"kind":{"type":"string",` +
		`"enum":["Agent","Channel","KVStore","ObjectStore"],` +
		`"description":"Only list objects of this kind. Default: all kinds."}},"additionalProperties":false}`
)

// listKinds is collab_list's default: every kind, in result order. Kinds
// whose CRD doesn't exist yet list nothing (the reconciler cache returns an
// empty list until their phase lands).
var listKinds = []string{reconciler.KindAgent, reconciler.KindKVStore, reconciler.KindObjectStore, reconciler.KindChannel}

func (s *Server) coreTools() []*tool {
	return []*tool{
		{name: ToolWhoami, group: config.GroupCore, description: descWhoami, schema: mustSchema(schemaWhoami), run: s.whoami},
		{name: ToolList, group: config.GroupCore, description: descList, schema: mustSchema(schemaList), run: s.list},
	}
}

// WhoamiAgent is the caller's Agent in a collab_whoami result.
type WhoamiAgent struct {
	Namespace string            `json:"namespace"`
	Name      string            `json:"name"`
	UID       string            `json:"uid"`
	Labels    map[string]string `json:"labels"`
}

// Modes is policy.mode, one entry per primitive.
type Modes struct {
	A2A     string `json:"a2a"`
	Channel string `json:"channel"`
	KV      string `json:"kv"`
	Object  string `json:"object"`
}

// WhoamiResult is collab_whoami's result. writer_of joins in phase 3
// (channels).
type WhoamiResult struct {
	SessionID string      `json:"session_id"`
	Agent     WhoamiAgent `json:"agent"`
	ShortID   string      `json:"short_id"`
	Modes     Modes       `json:"modes"`
}

// ShortID is the glossary's short_id: the last 8 hex characters of a
// session UUID. kagent session IDs are UUIDv7, whose first 48 bits are a
// millisecond timestamp, so the first 8 hex characters are shared by sessions
// created within about a minute of each other; the last 8 are random.
func ShortID(sessionID string) string {
	hex := strings.ReplaceAll(sessionID, "-", "")
	if len(hex) > 8 {
		hex = hex[len(hex)-8:]
	}
	return hex
}

func (s *Server) whoami(_ context.Context, p identity.Principal, _ json.RawMessage) (any, error) {
	labels := maps.Clone(p.Agent.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	return WhoamiResult{
		SessionID: p.SessionID,
		Agent:     WhoamiAgent{Namespace: p.Agent.Namespace, Name: p.Agent.Name, UID: p.Agent.UID, Labels: labels},
		ShortID:   ShortID(p.SessionID),
		Modes:     Modes{A2A: s.modes.A2A, Channel: s.modes.Channel, KV: s.modes.KV, Object: s.modes.Object},
	}, nil
}

// ListItem is one object in a collab_list result. ObjectStore objects join
// in phase 5 (objects).
type ListItem struct {
	Kind        string   `json:"kind"`
	Name        string   `json:"name"` // ns/name
	Description string   `json:"description"`
	Verbs       []string `json:"verbs"`
}

// ListResult is collab_list's result.
type ListResult struct {
	Items []ListItem `json:"items"`
}

type listArgs struct {
	Kind string `json:"kind"`
}

// list returns the objects the caller holds at least one verb on
// (policy.Engine.Verbs), in all namespaces, without the caller's own Agent.
// Channels are only listed for their writer once they exist (phase 3).
func (s *Server) list(ctx context.Context, p identity.Principal, raw json.RawMessage) (any, error) {
	var args listArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidArgument("invalid arguments")
	}
	kinds := listKinds
	if args.Kind != "" {
		kinds = []string{args.Kind}
	}
	subject := subjectOf(p)
	out := ListResult{Items: []ListItem{}}
	for _, kind := range kinds {
		metas, err := s.cache.ListAll(ctx, kind)
		if err != nil {
			return nil, err
		}
		for _, m := range metas {
			if kind == reconciler.KindAgent && m.Namespace == p.Agent.Namespace && m.Name == p.Agent.Name {
				continue
			}
			verbs := s.policy.Verbs(ctx, subject, kind, m.Namespace, m.Name)
			if len(verbs) == 0 {
				continue
			}
			out.Items = append(out.Items, ListItem{Kind: kind, Name: m.Namespace + "/" + m.Name, Description: m.Description, Verbs: verbs})
		}
	}
	return out, nil
}
