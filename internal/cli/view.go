package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/drhythm/ghostwriter/internal/view"
)

func (a *App) newViewCmd() *cobra.Command {
	var (
		port      int
		noBrowser bool
	)
	cmd := &cobra.Command{
		Use:   "view",
		Short: "Serve the song as a bare page in your browser",
		Long: `Serve the lyrics on loopback and open them in the default browser.

The page contains only the song: title, one heading per written section, and the
lyrics. No navigation, metadata, or controls. It re-reads the files every couple
of seconds, so an edit in your editor appears without restarting the server.

The server binds 127.0.0.1 only and picks a free port unless --port is given.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := a.song(); err != nil {
				return err
			}
			ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
			if err != nil {
				return fmt.Errorf("listen on port %d: %w", port, err)
			}
			url := "http://" + ln.Addr().String() + "/"
			srv := &http.Server{
				Handler:           view.Handler(a.Dir),
				ReadHeaderTimeout: 5 * time.Second,
			}
			serveErr := make(chan error, 1)
			go func() { serveErr <- srv.Serve(ln) }()

			p := a.prompt(!isTTY(cmd))
			p.Success("serving %s", url)
			p.Info("ctrl-c to stop")
			if !noBrowser {
				if err := openBrowser(url); err != nil {
					p.Warn("could not open a browser: %v", err)
					p.Info("open %s manually", url)
				}
			}

			ctx, cancel := a.context()
			defer cancel()
			select {
			case <-ctx.Done():
			case err := <-serveErr:
				if !errors.Is(err, http.ErrServerClosed) {
					return fmt.Errorf("serve: %w", err)
				}
				return nil
			}

			// A short grace period is enough: the only in-flight work is a
			// local file read.
			shutdown, cancelShutdown := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancelShutdown()
			_ = srv.Shutdown(shutdown)
			return nil
		},
	}
	cmd.Flags().IntVar(&port, "port", 0, "port on 127.0.0.1 (0 picks a free one)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the URL without opening a browser")
	return cmd
}

// openBrowser launches the platform handler without waiting for it. A failure
// is not fatal: the URL is printed either way.
func openBrowser(url string) error {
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
		return err
	}
	// Reap the child so a long view session does not accumulate zombies.
	go func() { _ = cmd.Wait() }()
	return nil
}
