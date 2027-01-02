package statedir

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// MaxAnswerBytes is the most that is kept of what an agent answered in words.
const MaxAnswerBytes = 256 << 10

// AnswerPath returns where the whole answer of the run that left log is, next to
// that log.
func AnswerPath(log string) string { return strings.TrimSuffix(log, ".log") + ".answer.md" }

// SaveAnswer keeps the answer of the run that leaves its log at log. A longer one than
// MaxAnswerBytes loses its end. The file replaces an earlier one whole.
func SaveAnswer(log, answer string) error {
	if len(answer) > MaxAnswerBytes {
		answer = strings.ToValidUTF8(answer[:MaxAnswerBytes], "")
	}
	file, err := os.CreateTemp(filepath.Dir(log), ".answer-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name()) // gone after the rename
	_, writeErr := file.WriteString(answer)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), AnswerPath(log))
}
