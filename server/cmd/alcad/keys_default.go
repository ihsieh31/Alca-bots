//go:build !linux || !alca_m7

package main

import "github.com/ihsieh31/alca-bots/server/internal/foundation/vault"

func coordinatorKeys(Config) (vault.KeySource, func(), error) {
	return vault.NewKeychain("dev.alca.alcad", "master"), func() {}, nil
}
