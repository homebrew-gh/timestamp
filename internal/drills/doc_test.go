// Package drills holds the slow, real-binary durability drills required
// before any phase closes (INVARIANTS.md §4.20). Every drill is behind the
// `drills` build tag and is excluded from the default test run; this
// untagged file only keeps `go test ./internal/drills` and `go vet` from
// failing with "build constraints exclude all Go files". See README.md.
package drills
