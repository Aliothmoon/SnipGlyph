//go:build !windows

package shellexec

import "errors"

const (
	ShowHidden = 0
	ShowNormal = 1
)

var errUnsupported = errors.New("shellexec: only on Windows")

func Start(file, args, dir string)                       {}
func StartVerb(verb, file, args, dir string, show int32) {}
func Run(verb, file, args, dir string, show int32) error { return errUnsupported }
func Go(fn func())                                       { go fn() }
func Init()                                              {}
func RefreshEnv() bool                                   { return false }
