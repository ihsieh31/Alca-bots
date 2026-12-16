//go:build !darwin && !linux

package host

func processStartIdentity(pid int) (string, error) { return "", errWorkerStopUnconfirmed }
