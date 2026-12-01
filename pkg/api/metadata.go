package api

import (
	"bytes"
	"encoding/json"
	"io"
)

// Metadata is caller-supplied display context. It is separate from labels and
// is never consulted for ownership, authorization, policy or attribution.
type Metadata map[string]json.RawMessage

const MaxMetadataBytes = 16 << 10
const MaxMetadataDepth = 12

// Validate bounds serialized size and nesting while preserving numeric precision.
func (m Metadata) Validate() error {
	if len(m) == 0 {
		return nil
	}
	raw, err := json.Marshal(m)
	if err != nil || len(raw) > MaxMetadataBytes {
		return Errorf(CodeInvalidRequest, "metadata must be a JSON object of at most %d bytes", MaxMetadataBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	depth := 0
	for {
		token, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return Errorf(CodeInvalidRequest, "metadata contains invalid JSON")
		}
		switch token {
		case json.Delim('{'), json.Delim('['):
			depth++
			if depth > MaxMetadataDepth {
				return Errorf(CodeInvalidRequest, "metadata may nest up to %d levels", MaxMetadataDepth)
			}
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
	}
}
