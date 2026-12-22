package cli

import (
	"testing"
)

func TestDeliverCommandArguments(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		nil, {"--squash"}, {"t_0001", "extra"}, {"t_0001", "--squash", "--merge"}, {"t_0001", "--force"}, {"t_0001", "--push"},
	} {
		if err := deliverTask(t.Context(), nil, args); ExitStatus(err) != 2 {
			t.Errorf("deliver %q = %v, want usage error", args, err)
		}
	}
}
