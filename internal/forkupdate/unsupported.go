//go:build !linux && !darwin

package forkupdate

const RestartCode = 77

func Managed() bool                { return false }
func ReportReady()                 {}
func Supervise(_, _, _ string) int { return 1 }
