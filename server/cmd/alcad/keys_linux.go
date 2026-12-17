//go:build linux && alca_m7

package main

import "github.com/ihsieh31/alca-bots/server/internal/foundation/vault"

func coordinatorKeys(cfg Config) (vault.KeySource, func(), error) {
	source, err := vault.NewSystemdKey(cfg.ServiceUID)
	if err != nil {
		return nil, nil, err
	}
	return source, func() { _ = source.Close() }, nil
}
