package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/helper"
	"github.com/arminmacx/leftoff-mem/internal/pairing"
	"github.com/arminmacx/leftoff-mem/internal/remote"
)

// pairTimeout covers connecting to the server and pairing;
// helperStopTimeout covers asking the running helper to stop.
const (
	pairTimeout       = 30 * time.Second
	helperStopTimeout = 3 * time.Second
)

// pairCommand runs `leftoff pair <code> [-name <device>]` (SPEC.md §3b).
func pairCommand(dir string, args []string) error {
	codeText, device, err := pairArgs(args)
	if err != nil {
		return err
	}
	return pairWith(dir, codeText, device)
}

// pairWith pairs this computer using a pasted code (also the installer's
// pairing step); an empty device name means the host name.
func pairWith(dir, codeText, device string) error {
	code, err := pairing.Decode(codeText)
	if err != nil {
		return err
	}
	if device == "" {
		if device, err = os.Hostname(); err != nil || device == "" {
			device = "computer"
		}
	}
	if old, ok, _ := remote.Load(dir); ok && old.URL != code.URL {
		fmt.Printf("This computer was paired with %s; it now pairs with %s instead.\n", old.URL, code.URL)
	}
	ctx, cancel := context.WithTimeout(context.Background(), pairTimeout)
	defer cancel()
	cfg, admin, err := remote.Pair(ctx, code, device)
	if err != nil {
		return pairError(code, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := remote.Save(dir, cfg); err != nil {
		return err
	}
	if err := remote.ClearCards(dir); err != nil {
		fmt.Println("Couldn't clear the cards saved from the earlier pairing:", err)
	}
	fmt.Printf("Paired with %s as %q.\n", cfg.URL, cfg.Device)
	if admin != nil {
		fmt.Printf("\nThis computer set up the server. The admin login for its web page (shown only now):\n\n"+
			"  user:           %s\n  password:       %s\n  recovery code:  %s\n\n"+
			"Sign in at %s and change the password in Settings if you like.\n"+
			"Keep the recovery code somewhere safe: it resets the password from the sign-in page.\n",
			admin.User, admin.Password, admin.RecoveryCode, cfg.URL)
	}
	restartHelper()
	return nil
}

// unpairCommand runs `leftoff unpair`: back to local mode.
func unpairCommand(dir string) error {
	cfg, ok, err := remote.Load(dir)
	if err != nil {
		return err
	}
	if !ok {
		fmt.Println("This computer isn't paired with a server; it already uses its local memory.")
		return nil
	}
	if err := remote.Remove(dir); err != nil {
		return err
	}
	if err := remote.ClearCards(dir); err != nil {
		fmt.Println("Couldn't remove the cards saved from the server:", err)
	}
	fmt.Printf("Unpaired from %s. This computer uses its local memory again.\n"+
		"To remove it from the server's list too, open the server's Settings → Devices.\n", cfg.URL)
	restartHelper()
	return nil
}

// pairArgs reads `<code> [-name n]` with the option before or after the code.
func pairArgs(args []string) (code, name string, err error) {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	nameFlag := fs.String("name", "", "this computer's name on the server (default: its host name)")
	usage := errors.New("usage: leftoff pair [-name <device>] <pairing code>  (copy the code from the server's page or Settings → Devices)")
	if err := fs.Parse(args); err != nil {
		return "", "", err
	}
	if fs.NArg() == 0 {
		return "", "", usage
	}
	code = fs.Arg(0)
	if err := fs.Parse(fs.Args()[1:]); err != nil { // options after the code
		return "", "", err
	}
	if fs.NArg() != 0 {
		return "", "", usage
	}
	return code, *nameFlag, nil
}

func pairError(code pairing.Code, err error) error {
	var re *remote.Error
	switch {
	case errors.As(err, &re) && re.Status == http.StatusConflict:
		return errors.New("this server was already set up by another device. If that wasn't you, reset the server's data and set it up again")
	case errors.As(err, &re) && re.Status == http.StatusUnauthorized:
		return errors.New("the pairing code is unknown, used or expired; make a new one on the server's page (Settings → Devices)")
	case errors.As(err, &re):
		return fmt.Errorf("the server refused the pairing: %s", re.Msg)
	case strings.Contains(err.Error(), "not the paired one"):
		return fmt.Errorf("the server at %s has a different certificate than the code says. Make sure you copied the code from that server, or someone may be in between: %w", code.URL, err)
	default:
		return fmt.Errorf("can't reach the server at %s (is it running, and is port %s open in the firewall?): %w", code.URL, portOfURL(code.URL), err)
	}
}

func portOfURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Port() != "" {
		return u.Port()
	}
	return "443"
}

// restartHelper stops a running helper so the next hook starts it in the
// new mode. A helper too old to know the request is named instead.
func restartHelper() {
	addr := helper.Addr()
	if !helper.Listening(addr) {
		return
	}
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/api/v1/shutdown", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: helperStopTimeout, Transport: &http.Transport{Proxy: nil}}).Do(req)
	if err == nil {
		resp.Body.Close()
	}
	if err != nil || resp.StatusCode != http.StatusAccepted {
		fmt.Println("The leftoff helper running now is older and keeps the old mode until it stops; stop it (it starts again with the next AI session).")
		return
	}
	fmt.Println("The leftoff helper restarts with the next AI session.")
}
