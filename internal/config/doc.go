// Package config loads, validates and canonicalizes GoWorkerAI operator
// manifests (apiVersion goworker/v1) and validates task inputs against the
// workflows they declare.
//
// A manifest is trusted, local operator configuration written in YAML or
// JSON. Load decodes it strictly, materializes instructions files and returns
// a normalized Config. Canonical serializes that Config into the JSON
// snapshot stored as an immutable revision, and Parse reads such a snapshot
// back without touching the file system.
//
// # Adapters and the domain
//
// The package knows no adapter by name. Callers pass the Adapters they can
// run to Load, Parse, Validate and Canonical, which use them to validate
// profiles and to default native.shell. Config.Catalog maps a loaded
// manifest to the domain types in internal/domain/workflow.
//
// # Strict decoding
//
// YAML and JSON are decoded into the same model. Unknown fields (matched
// case-sensitively), duplicate keys, values of the wrong type and trailing
// documents are rejected. YAML anchors, aliases, merge keys, explicit tags,
// floating point and timestamp scalars, and non-string mapping keys are
// refused, so the meaning of a manifest never depends on YAML-specific
// features.
//
// # Normalization
//
// Load, Parse, Validate and Canonical all work on the same normalized form:
//
//   - durations are rewritten with time.Duration.String, so "5m" and "300s"
//     both become "5m0s";
//   - missing timeouts take DefaultProfileTimeout, DefaultCheckTimeout (only
//     when a check command is set) and DefaultApprovalTimeout;
//   - an empty isolation becomes "none" and an empty native shell becomes the
//     adapter default ("read-only" for codex, "none" for fake);
//   - paths are cleaned with filepath.Clean;
//   - empty lists and maps are dropped.
//
// # Canonical JSON
//
// Canonical output is compact JSON produced by encoding/json without HTML
// escaping: object fields follow struct declaration order, map keys are
// sorted and optional fields holding zero values are omitted. Comments, key
// order and formatting do not survive decoding, so semantically equal YAML
// and JSON manifests yield byte-identical snapshots and therefore the same
// digest.
//
// # Errors
//
// Problems are reported as Errors, a list of *Error values that carry a
// stable Code (such as UNKNOWN_PROFILE, FORWARD_REF or INPUT_INVALID) and a
// Path such as "workflows.fix.steps[2].of[0]".
package config
