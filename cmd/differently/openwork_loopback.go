package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func startOpenWorkForwards(ctx, owner context.Context, kubeContext string, request openWorkRequest) (context.CancelFunc, error) {
	if practiceRun != nil {
		return nil, errPracticeOnly
	}
	run, cancel := context.WithCancel(owner)
	web, api := request.localPorts()
	for _, service := range []struct {
		name          string
		local, remote int
	}{{"den-web", web, openWorkWebServicePort}, {"den-api", api, openWorkAPIServicePort}} {
		command := exec.CommandContext(run, "kubectl", "--context", kubeContext, "-n", request.Namespace,
			"port-forward", "--address", "127.0.0.1", "service/"+openWorkRelease+"-"+service.name,
			fmt.Sprintf("%d:%d", service.local, service.remote))
		command.Stderr = io.Discard
		output, err := command.StdoutPipe()
		if err == nil {
			err = command.Start()
		}
		if err != nil {
			cancel()
			return nil, fmt.Errorf("OpenWork is installed. Could not start the local %s forward", service.name)
		}
		started := make(chan bool, 1)
		go func() {
			scanner := bufio.NewScanner(output)
			found := false
			for scanner.Scan() {
				if !found && strings.HasPrefix(scanner.Text(), "Forwarding from 127.0.0.1:") {
					found = true
					started <- true
				}
			}
			_ = command.Wait()
			if !found {
				started <- false
			}
			cancel()
		}()
		startup, stop := context.WithTimeout(ctx, 15*time.Second)
		select {
		case ok := <-started:
			stop()
			if ok {
				continue
			}
		case <-startup.Done():
			stop()
		}
		cancel()
		return nil, fmt.Errorf("OpenWork is installed. The local %s forward did not start on port %d", service.name, service.local)
	}
	return cancel, nil
}

func loopbackOpenWorkProbe(o openWorkRequest) func(context.Context, string, string) ([]byte, error) {
	web, api := o.localPorts()
	webOrigin, _ := o.origins()
	return func(ctx context.Context, host, path string) ([]byte, error) {
		var target string
		switch {
		case host == "127.0.0.1:"+strconv.Itoa(api) && path == "/v1/auth/bootstrap/status":
			target = "http://127.0.0.1:" + strconv.Itoa(api) + "/v1/auth/bootstrap/status"
		case host == "127.0.0.1:"+strconv.Itoa(web) && path == "/setup":
			target = "http://127.0.0.1:" + strconv.Itoa(web) + "/setup"
		default:
			return nil, fmt.Errorf("invalid OpenWork loopback target")
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		if path != "/setup" {
			request.Header.Set("Origin", webOrigin)
		}
		transport := &http.Transport{}
		defer transport.CloseIdleConnections()
		c := http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := c.Do(request)
		if err != nil {
			return nil, fmt.Errorf("could not reach OpenWork on loopback. Check the Den web and API port-forwards")
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("OpenWork returned HTTP %d on the local setup path", res.StatusCode)
		}
		if path == "/setup" {
			return nil, nil
		}
		if res.Header.Get("Access-Control-Allow-Origin") != webOrigin || res.Header.Get("Access-Control-Allow-Credentials") != "true" {
			return nil, fmt.Errorf("Den API did not accept the local Den Web origin for sign-in")
		}
		return io.ReadAll(io.LimitReader(res.Body, 4096))
	}
}
