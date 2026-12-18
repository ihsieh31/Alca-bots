//go:build darwin && alca_native_auth

package host

func nativeProbe() authProbe { return probeClaudeAuth }
