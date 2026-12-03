// Package fl1nt collects the low-level primitives shared by the v0lka agent
// stack: leaf packages that serve LLM and agent-loop plumbing, and the
// security floor those loops stand on (path containment, hardened I/O,
// process containment, untrusted-content wrapping).
//
// fl1nt is the bottom of the dependency chain. It depends only on the Go
// standard library (plus deliberately reviewed, pinned third-party
// dependencies) and never imports sp4rk, flowsh or c0wrk — extraction is
// one-way, per c0wrk ADR-140 ("fl1nt extraction"). Consumers (sp4rk, c0wrk)
// import fl1nt packages directly; no re-export layers exist.
//
// The module starts nearly empty by design: packages arrive through reviewed
// waves — strangler waves from sp4rk and descend waves from c0wrk (c0wrk
// ADR-140 §7) — each carrying code and tests together.
package fl1nt
