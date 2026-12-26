// Package manifest loads, validates and canonicalizes GoWorkerAI operator
// manifests (apiVersion goworker/v1).
//
// A manifest is trusted, local operator configuration written in YAML or
// JSON. Load decodes it strictly, materializes instructions files and
// returns a workflow catalog. LoadSnapshot produces the canonical JSON
// stored as an immutable revision. Parse reads a snapshot without touching
// the file system and returns its catalog. ParseSnapshot also returns the
// canonical JSON for publication.
//
// # Adapters and the domain
//
// The package knows no adapter by name. Callers pass the Adapters they can
// run. The package validates the access and network of each profile against
// the combinations those adapters can enforce before mapping the manifest to internal/workflows.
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
// All entry points use the same normalized form:
//
//   - durations are rewritten with time.Duration.String, so "5m" and "300s"
//     both become "5m0s";
//   - missing timeouts take DefaultProfileTimeout and DefaultCheckTimeout (only
//     when a check command is set); a valid approvals.timeout moves to
//     rails.approval.timeout, whose default comes from the built-in rails, and
//     an invalid one stays where it is so that validation reports it there;
//   - an empty isolation becomes "none" and an empty access becomes "read_only";
//   - paths are cleaned with filepath.Clean;
//   - empty lists and maps are dropped, except rails lists, which are kept as
//     written; the built-in rails lists are added to them unless
//     inherit_defaults is false.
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
// stable Code (such as UNKNOWN_PROFILE or FORWARD_REF) and a
// Path such as "workflows.fix.steps[2].of[0]".
package manifest
