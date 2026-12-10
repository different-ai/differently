package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"time"

	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
	"github.com/spf13/cobra"
)

func startLocalSandboxPort(ctx, owner context.Context, c *client.Client, sandbox api.Sandbox, port int) (string, context.CancelFunc, error) {
	if port < 1 || port > 65535 {
		return "", nil, fmt.Errorf("port must be 1–65535")
	}
	path := "/v1/sandboxes/" + url.PathEscape(sandbox.ID) + "/local-port/" + strconv.Itoa(port)
	if err := c.CheckLocalPort(ctx, sandbox.ID, port); err != nil {
		return "", nil, fmt.Errorf("local forwarding is unavailable: %w. Choose a local-capable pool or explicitly publish a gateway link", err)
	}
	target, err := url.Parse(c.BaseURL + path)
	if err != nil {
		return "", nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	address := "http://" + listener.Addr().String()
	run, closeForward := context.WithCancel(owner)
	if sandbox.ExpiresAt != nil {
		deadline, cancelDeadline := context.WithDeadline(run, *sandbox.ExpiresAt)
		go func() { <-deadline.Done(); closeForward(); cancelDeadline() }()
	}
	proxy := &httputil.ReverseProxy{
		Transport: c.HTTP.Transport,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(target)
			req.Out.Header.Del("Cookie")
			req.Out.Header.Del("X-Api-Key")
			req.Out.Header.Set("Authorization", "Bearer "+c.APIKey)
		},
		ModifyResponse: func(response *http.Response) error {
			response.Header.Set("Cache-Control", "no-store")
			response.Header.Del("Set-Cookie")
			if raw := response.Header.Get("Location"); raw != "" {
				location, err := url.Parse(raw)
				if err != nil || location.Host != "" || location.IsAbs() {
					return fmt.Errorf("the sandbox requested an external redirect")
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "Local sandbox forwarding is unavailable", http.StatusBadGateway)
		},
	}
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return run },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host != listener.Addr().String() || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				http.Error(w, "Use the local sandbox address on this machine", http.StatusForbidden)
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" && origin != address {
				http.Error(w, "Cross-origin access is unavailable", http.StatusForbidden)
				return
			}
			proxy.ServeHTTP(w, r)
		}),
	}
	go func() { <-run.Done(); _ = server.Close() }()
	go func() { _ = server.Serve(listener); closeForward() }()
	return address, closeForward, nil
}

func sandboxOpenCmd() *cobra.Command {
	var noOpen bool
	command := &cobra.Command{Use: "open ID PORT", Args: cobra.ExactArgs(2),
		Short: "Open a sandbox app through a loopback-only forward",
		RunE: func(cmd *cobra.Command, args []string) error {
			port, err := strconv.Atoi(args[1])
			if err != nil || port < 1 || port > 65535 {
				return fmt.Errorf("port must be 1–65535")
			}
			c := cli()
			sb, err := c.GetSandbox(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return serveSandboxPort(cmd, c, sb, port, "", noOpen)
		},
	}
	command.Flags().BoolVar(&noOpen, "no-open", false, "Print the local URL without opening a browser")
	return command
}

func serveSandboxPort(cmd *cobra.Command, c *client.Client, sandbox api.Sandbox, port int, path string, noOpen bool) error {
	run, cancel := context.WithCancel(cmd.Context())
	if sandbox.ExpiresAt != nil {
		deadline, expire := context.WithDeadline(run, *sandbox.ExpiresAt)
		defer expire()
		run = deadline
	}
	defer cancel()
	local, stop, err := startLocalSandboxPort(run, run, c, sandbox, port)
	if err != nil {
		return err
	}
	defer stop()
	address := local + path
	fmt.Fprintln(cmd.OutOrStdout(), address)
	if !noOpen {
		if err := openBrowser(address); err != nil {
			fmt.Fprintln(cmd.ErrOrStderr(), "Open the local URL in your browser.")
		}
	}
	<-run.Done()
	return nil
}
