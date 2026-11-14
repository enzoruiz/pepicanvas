package backup

import "errors"

// ErrTargetNotEmpty reports a restore target that already holds relations; a
// restore only ever loads into a clean, isolated database.
var ErrTargetNotEmpty = errors.New("backup: restore target is not empty")

// Check is one integrity query run on a restored database; any violation
// makes the restore not valid.
type Check struct {
	Name       string `json:"name"`
	Violations int64  `json:"violations"`
}
