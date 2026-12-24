package manifest

import (
	"fmt"
	"slices"
	"strings"
)

// Error codes reported in Error.Code. Codes are stable identifiers meant for
// programs; messages are meant for humans and may change.
const (
	CodeSyntax             = "SYNTAX"
	CodeUnsupportedYAML    = "UNSUPPORTED_YAML"
	CodeDuplicateKey       = "DUPLICATE_KEY"
	CodeUnknownField       = "UNKNOWN_FIELD"
	CodeInvalidType        = "INVALID_TYPE"
	CodeTooLarge           = "TOO_LARGE"
	CodeIO                 = "IO"
	CodeRequired           = "REQUIRED"
	CodeInvalidValue       = "INVALID_VALUE"
	CodeInvalidID          = "INVALID_ID"
	CodeInvalidPath        = "INVALID_PATH"
	CodeInvalidDuration    = "INVALID_DURATION"
	CodeConflict           = "CONFLICT"
	CodeUnsupported        = "UNSUPPORTED"
	CodeUnsupportedVersion = "UNSUPPORTED_API_VERSION"
	CodeUnknownAdapter     = "UNKNOWN_ADAPTER"
	CodeUnknownProject     = "UNKNOWN_PROJECT"
	CodeUnknownProfile     = "UNKNOWN_PROFILE"
	CodeUnknownStep        = "UNKNOWN_STEP"
	CodeDuplicateStep      = "DUPLICATE_STEP"
	CodeForwardRef         = "FORWARD_REF"
	CodeRailCeiling        = "RAIL_CEILING"
	CodeReviewMissing      = "REVIEW_MISSING"
)

// Error describes a single problem in a manifest or snapshot.
// Path uses dotted field names and [i] indices, for example
// "workflows.fix.steps[2].of[0]". It is empty for document-level problems.
type Error struct {
	Code    string
	Path    string
	Message string
}

func (e *Error) Error() string {
	if e.Path == "" {
		return e.Code + ": " + e.Message
	}
	return e.Code + " at " + e.Path + ": " + e.Message
}

// Errors is the error type returned for every manifest and snapshot
// problem. It always holds at least one *Error, and errors.As can extract
// either the whole list or its first *Error.
type Errors []*Error

func (es Errors) Error() string {
	if len(es) == 1 {
		return es[0].Error()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d configuration errors:", len(es))
	for _, e := range es {
		b.WriteString("\n\t")
		b.WriteString(e.Error())
	}
	return b.String()
}

// Unwrap exposes the individual errors to errors.Is and errors.As.
func (es Errors) Unwrap() []error {
	errs := make([]error, len(es))
	for i, e := range es {
		errs[i] = e
	}
	return errs
}

// Has reports whether es contains an error with the given code.
func (es Errors) Has(code string) bool {
	return slices.ContainsFunc(es, func(e *Error) bool { return e.Code == code })
}

func (es *Errors) add(code, path, format string, args ...any) {
	*es = append(*es, errorf(code, path, format, args...))
}

// err returns es as an error, or nil when it is empty. It avoids handing out
// a non-nil interface that wraps an empty list.
func (es Errors) err() error {
	if len(es) == 0 {
		return nil
	}
	return es
}

func errorf(code, path, format string, args ...any) *Error {
	return &Error{Code: code, Path: path, Message: fmt.Sprintf(format, args...)}
}

func newErrors(code, path, format string, args ...any) Errors {
	return Errors{errorf(code, path, format, args...)}
}
