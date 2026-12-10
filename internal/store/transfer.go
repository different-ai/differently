package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/different-ai/differently/internal/audit"
	"github.com/different-ai/differently/pkg/api"
)

// TransferStore supports offline copying. Import accepts an empty destination.
type TransferStore interface {
	Export(context.Context) ([]Change, error)
	Import(context.Context, []Change) error
}

// CheckTransfer verifies the complete audit chain and produces a stable
// representation across JSON encoders and database row orders.
func CheckTransfer(records []Change) ([]Change, error) {
	m := NewMemory()
	if err := m.Apply(records); err != nil {
		return nil, err
	}
	state := m.Dump()
	if len(state) == 0 || state[0].Table != TableMeta || bytes.Equal(state[0].Value, []byte(`""`)) {
		return nil, fmt.Errorf("source has no installation identity")
	}
	history := m.DumpAudit()
	if len(state)+len(history) != len(records) {
		return nil, fmt.Errorf("duplicate records in source")
	}
	events := make([]api.AuditEvent, len(history))
	for i, c := range history {
		if err := json.Unmarshal(c.Value, &events[i]); err != nil {
			return nil, err
		}
	}
	if len(events) > 0 && events[0].PrevHash != audit.Genesis {
		return nil, fmt.Errorf("invalid audit chain genesis")
	}
	if r := audit.Verify(events); !r.OK {
		return nil, fmt.Errorf("audit sequence %d: %s", r.BrokenAt, r.Problem)
	}
	return append(state, history...), nil
}
