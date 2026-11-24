package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/arminmacx/leftoff-mem/internal/auth"
	"github.com/arminmacx/leftoff-mem/internal/store"
)

// serverCommand runs `leftoff server <sub>` on the server machine.
func serverCommand(dir string, args []string) error {
	if len(args) != 1 || args[0] != "reset-admin" {
		return errors.New("server needs a subcommand: reset-admin")
	}
	password, err := auth.RandomPassword()
	if err != nil {
		return err
	}
	recovery, err := auth.RecoveryCode()
	if err != nil {
		return err
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	if err := store.ResetAdmin(context.Background(), dir, hash, auth.Digest(auth.NormalizeRecoveryCode(recovery))); err != nil {
		return err
	}
	fmt.Printf("The admin login was reset. Everyone signed in to the web page was signed out.\n\n"+
		"  user:           %s\n  password:       %s\n  recovery code:  %s\n\n"+
		"Sign in and change the password in Settings. Keep the recovery code somewhere safe:\n"+
		"it resets the password from the sign-in page if you forget it.\n", store.AdminName, password, recovery)
	return nil
}
