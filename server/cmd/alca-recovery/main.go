// Command alca-recovery is an offline operator tool. It never starts alcad.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ihsieh31/alca-bots/server/internal/edge/control/recovery"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	usage := errors.New("usage: alca-recovery REPO create DATA | list | verify ID SHA256 | restore ID SHA256")
	if len(args) < 2 {
		return usage
	}
	repo, err := recovery.Open(args[0])
	if err != nil {
		return err
	}
	switch {
	case args[1] == "create" && len(args) == 3:
		ref, err := repo.Now(ctx, args[2])
		if ref.ID != "" {
			fmt.Println(ref.ID, ref.SHA256)
		}
		return err
	case args[1] == "list" && len(args) == 2:
		ids, err := repo.List()
		for _, id := range ids {
			fmt.Println(id)
		}
		return err
	case args[1] == "verify" && len(args) == 4:
		return repo.Verify(ctx, recovery.Receipt{ID: args[2], SHA256: args[3]})
	case args[1] == "restore" && len(args) == 4:
		path, err := repo.Restore(ctx, recovery.Receipt{ID: args[2], SHA256: args[3]})
		if err == nil {
			fmt.Println(path)
		}
		return err
	}
	return usage
}
