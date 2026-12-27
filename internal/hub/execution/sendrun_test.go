package execution

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClipSendTextFitsEscapedEvidence(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"plain", strings.Repeat("quotes\"&\n", 120), strings.Repeat("\u00e9", 80)} {
		clipped := clipSendText(text, 60)
		once, _ := json.Marshal(clipped)
		twice, _ := json.Marshal(string(once[1 : len(once)-1]))
		if !utf8.ValidString(clipped) || len(twice)-2 > 60 || clipped != text && !strings.HasSuffix(clipped, "[clipped]") {
			t.Errorf("invalid clipped result %q (%d bytes)", clipped, len(twice)-2)
		}
	}
}
