package tesla_test

import (
	"context"
	"testing"

	"github.com/teslamotors/vehicle-command/pkg/proxy"

	"github.com/ekawough/omi-connect-tesla/internal/voice"
)

// Every command we offer must be one Tesla's library can build.
func TestEveryCommandExists(t *testing.T) {
	for name, c := range voice.Catalog {
		if c.Tesla == "" {
			continue
		}
		p := c.Params
		switch name {
		case "set_temp":
			p = map[string]any{"driver_temp": 21.0, "passenger_temp": 21.0}
		case "charge_limit":
			p = map[string]any{"percent": 80.0}
		}
		if _, err := proxy.ExtractCommandAction(context.Background(), c.Tesla, p); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
