//go:build !unix

package pgtools

import "os/exec"

// isolate keeps the default cancel behavior where process groups do not exist.
func isolate(*exec.Cmd) {}
