package eventstore

import (
	"context"
	"encoding/json"
)

// Metadata is the envelope context stored with every event. It carries
// correlation, causation, trace and actor identifiers only, never personal
// data, so it survives LGPD erasure unchanged.
type Metadata struct {
	CorrelationID string `json:"correlationId,omitempty"`
	CausationID   string `json:"causationId,omitempty"`
	Traceparent   string `json:"traceparent,omitempty"`
	ActorID       string `json:"actorId,omitempty"`
}

type metadataKey struct{}

// ContextWithMetadata returns ctx carrying md. The HTTP edge sets it once per
// request; write adapters read it when they append events.
func ContextWithMetadata(ctx context.Context, md Metadata) context.Context {
	return context.WithValue(ctx, metadataKey{}, md)
}

// MetadataFromContext returns the metadata carried by ctx, or the zero value.
func MetadataFromContext(ctx context.Context) Metadata {
	md, _ := ctx.Value(metadataKey{}).(Metadata)
	return md
}

// JSON encodes md as an object ("{}" when empty).
func (md Metadata) JSON() json.RawMessage {
	encoded, err := json.Marshal(md)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return encoded
}
