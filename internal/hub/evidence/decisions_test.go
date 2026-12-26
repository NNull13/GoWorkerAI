package evidence

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestDecisionRecordFitsAnEvent(t *testing.T) {
	record := Decision{Step: "route"}
	for i := range 110 {
		got := strings.Repeat("\x01", 200)
		record.Readings = append(record.Readings, workflows.Reading{Path: strconv.Itoa(i), Got: &got})
	}
	data, err := record.Data()
	var kept Decision
	if err == nil {
		err = json.Unmarshal(data, &kept)
	}
	if err != nil || len(data) > maxDecisionBytes || len(kept.Readings) == 0 || kept.Readings[len(kept.Readings)-1].Path != "109" {
		t.Errorf("record of %d bytes with %d readings, %v", len(data), len(kept.Readings), err)
	}
}
