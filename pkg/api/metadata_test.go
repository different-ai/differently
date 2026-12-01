package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMetadataBoundsApplyToNestedJSON(t *testing.T) {
	ok := Metadata{"any key": json.RawMessage(`{"a":[true,9223372036854775809,null,{"projectId":"caller"}]}`)}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []json.RawMessage{
		json.RawMessage(`"` + strings.Repeat("a", MaxMetadataBytes) + `"`),
		json.RawMessage(strings.Repeat("[", MaxMetadataDepth) + "0" + strings.Repeat("]", MaxMetadataDepth)),
		json.RawMessage("{"),
	} {
		if err := (Metadata{"value": raw}).Validate(); !IsCode(err, CodeInvalidRequest) {
			t.Errorf("expected invalid_request, got %v", err)
		}
	}
}
