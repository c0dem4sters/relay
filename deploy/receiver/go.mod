// Standalone module for the local smoke-test webhook receiver. Kept out of the
// main relay module (its own go.mod) so it never touches relay's go.mod/go.sum.
// Standard library only -- no go.sum needed.
module relay-receiver

go 1.25
