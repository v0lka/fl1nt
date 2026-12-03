// Package fl1nt collects low-level primitives for LLM and agent loops, and
// the security floor those loops stand on (path containment, hardened I/O,
// process containment, untrusted-content wrapping).
//
// fl1nt is a leaf library: it sits at the bottom of the dependency chain,
// depends on the Go standard library plus deliberately reviewed, pinned
// third-party dependencies, and never depends on the applications that import
// it. Consumers import fl1nt packages directly; no re-export layers exist.
//
// Each primitive is documented where it lives: by its package doc comment and
// by the specification for its domain under specs/, and the decisions that
// shape it are recorded under specs/decisions/ — the boundary rules governing
// this repository are decision 001 there.
package fl1nt
