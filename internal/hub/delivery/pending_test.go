package delivery

import (
	"context"
	"errors"
	"testing"
)

func TestPendingDeliveriesWait(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		begins    map[string]string // task to root
		ends      []string
		root      string
		cancelled bool
		wantErr   error
	}{
		{name: "another root does not wait", begins: map[string]string{"t1": "a"}, root: "b", cancelled: true},
		{name: "a root without deliveries", root: "a", cancelled: true},
		{name: "every delivery ended", begins: map[string]string{"t1": "a", "t2": "a"}, ends: []string{"t1", "t2"}, root: "a", cancelled: true},
		{name: "a delivery is still open", begins: map[string]string{"t1": "a", "t2": "a"}, ends: []string{"t1"}, root: "a", cancelled: true, wantErr: context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var p pendingDeliveries
			for id, root := range tt.begins {
				p.begin(id, root)
			}
			for _, id := range tt.ends {
				p.end(id)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.cancelled {
				cancel()
			}
			if err := p.wait(ctx, tt.root); !errors.Is(err, tt.wantErr) {
				t.Errorf("wait = %v, want %v", err, tt.wantErr)
			}
		})
	}
}
