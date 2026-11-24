package main

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"runtime"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/helper"
	"github.com/arminmacx/leftoff-mem/internal/remote"
)

// uiStartWait is how long "leftoff ui" waits for the helper to start.
const uiStartWait = 5 * time.Second

// uiCommand starts the helper if needed and opens the dashboard.
func uiCommand(dir string) error {
	if cfg, paired, err := remote.Load(dir); err != nil {
		return err
	} else if paired {
		return openBrowser(cfg.URL + "/") // the dashboard lives on the server
	}
	addr := helper.Addr()
	if err := helper.Ensure(context.Background(), dir, addr, uiStartWait); err != nil {
		return err
	}
	url := "http://" + addr + "/"
	// A helper from before the dashboard existed answers "/" with 404.
	if resp, err := http.Get(url); err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return fmt.Errorf("the leftoff helper running at %s is older than this leftoff and has no dashboard; stop it (it restarts on the next AI session) and run leftoff ui again", addr)
		}
	}
	return openBrowser(url)
}

func openBrowser(url string) error {
	fmt.Println("leftoff dashboard:", url)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		fmt.Println("open that address in your browser")
		return nil
	}
	return cmd.Process.Release()
}
