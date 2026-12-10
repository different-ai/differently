package config

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/different-ai/differently/pkg/api"
)

// The example catalog is what operators copy into demoGallery, so it must
// decode without unknown fields and pass the same validation.
func TestGalleryExampleIsValid(t *testing.T) {
	raw, err := os.ReadFile("../../examples/gallery/gallery.json")
	if err != nil {
		t.Fatal(err)
	}
	var gallery api.DemoConfig
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&gallery); err != nil {
		t.Fatal(err)
	}
	if err := ValidateDemos(gallery); err != nil {
		t.Fatal(err)
	}
	for _, demo := range gallery.Demos {
		if demo.Enabled {
			t.Errorf("demo %s is enabled; the example must stay opt-in", demo.ID)
		}
	}
}
