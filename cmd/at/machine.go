package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/rakunlabs/at/internal/devmachine"
)

// `at machine connect` shares a folder of this computer with AT as a
// Developer Space backend. It needs no server configuration: only the AT
// address and, the first time, the pairing token from Developer Spaces →
// Computers → Add computer. The credential it receives is kept in the user's
// config folder, so later runs need neither.

const machineUsage = `usage:
  at machine connect --server https://at.example.com --token atpair_…   pair once and connect
  at machine connect                                                     connect again (saved credential)
  at machine connect --root ~/code                                       share another folder
  at machine connect --insecure-skip-verify …                            accept a self-signed certificate (saved)
  at machine status                                                      show the saved pairing
  at machine forget                                                      delete the saved credential

The computer keeps an outbound connection to AT; no port is opened. Commands
the AT agents run on it execute as the account running this command, inside
the shared folder (default: ~/at-workspace).`

// machineCommandRequested reports whether the arguments ask for `at machine`.
// Like --version, it runs before any server bootstrap.
func machineCommandRequested(args []string) bool {
	return len(args) > 0 && args[0] == "machine"
}

type machineConfig struct {
	Server     string `json:"server"`
	MachineID  string `json:"machine_id"`
	Name       string `json:"name"`
	Credential string `json:"credential"`
	Root       string `json:"root"`
	// InsecureSkipVerify skips TLS certificate verification for this server.
	InsecureSkipVerify bool `json:"insecure_skip_verify,omitempty"`
}

func machineConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "at", "machine.json"), nil
}

func loadMachineConfig() (machineConfig, string, error) {
	path, err := machineConfigPath()
	if err != nil {
		return machineConfig{}, "", err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return machineConfig{}, path, nil
	}
	if err != nil {
		return machineConfig{}, path, err
	}
	var cfg machineConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return machineConfig{}, path, fmt.Errorf("read %s: %w", path, err)
	}
	return cfg, path, nil
}

func saveMachineConfig(path string, cfg machineConfig) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(cfg, "", "  ")
	// The credential is a secret: owner-only.
	return os.WriteFile(path, data, 0o600)
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

func defaultMachineRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "at-workspace"
	}
	return filepath.Join(home, "at-workspace")
}

func runMachineCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 {
		fmt.Fprintln(stderr, machineUsage)
		return 2
	}
	switch args[1] {
	case "connect":
		return runMachineConnect(args[2:], stdout, stderr)
	case "status":
		cfg, path, err := loadMachineConfig()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if cfg.Credential == "" {
			fmt.Fprintf(stdout, "not paired (%s)\n", path)
			return 0
		}
		fmt.Fprintf(stdout, "paired as %q with %s\nshared folder: %s\nconfig: %s\n", cfg.Name, cfg.Server, cfg.Root, path)
		return 0
	case "forget":
		_, path, err := loadMachineConfig()
		if err == nil {
			err = os.Remove(path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintln(stdout, "saved credential deleted; remove the computer under Developer Spaces → Computers as well")
		return 0
	default:
		fmt.Fprintln(stderr, machineUsage)
		return 2
	}
}

func runMachineConnect(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("machine connect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", "", "AT address, e.g. https://at.example.com")
	token := fs.String("token", "", "one-time pairing token from Developer Spaces → Computers")
	root := fs.String("root", "", "folder to share (default: the saved one, or ~/at-workspace)")
	insecure := fs.Bool("insecure-skip-verify", false, "do not verify the server's TLS certificate (self-signed test servers only; saved, pass =false to turn off)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	insecureSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "insecure-skip-verify" {
			insecureSet = true
		}
	})
	cfg, path, err := loadMachineConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *server != "" {
		cfg.Server = strings.TrimSuffix(strings.TrimSpace(*server), "/")
	}
	if *root != "" {
		cfg.Root = expandHome(*root)
	}
	if insecureSet {
		cfg.InsecureSkipVerify = *insecure
	}
	if cfg.InsecureSkipVerify {
		fmt.Fprintln(stderr, "warning: TLS certificate verification is off; the connection can be intercepted")
	}
	if cfg.Root == "" {
		cfg.Root = defaultMachineRoot()
	}
	if abs, err := filepath.Abs(cfg.Root); err == nil {
		cfg.Root = abs
	}
	if err := os.MkdirAll(cfg.Root, 0o755); err != nil {
		fmt.Fprintf(stderr, "cannot create the shared folder %s: %v\n", cfg.Root, err)
		return 1
	}
	if cfg.Server == "" {
		fmt.Fprintln(stderr, "--server is required the first time\n\n"+machineUsage)
		return 2
	}
	agent := &devmachine.Agent{Server: cfg.Server, Root: cfg.Root, Version: version + " " + commit, InsecureSkipVerify: cfg.InsecureSkipVerify}
	if *token != "" {
		paired, err := pairMachine(cfg.Server, *token, agent.Hello(), cfg.InsecureSkipVerify)
		if err != nil {
			fmt.Fprintln(stderr, "pairing failed:", err)
			return 1
		}
		cfg.MachineID, cfg.Name, cfg.Credential = paired.MachineID, paired.Name, paired.Credential
		if err := saveMachineConfig(path, cfg); err != nil {
			fmt.Fprintln(stderr, "could not save the credential:", err)
			return 1
		}
		fmt.Fprintf(stdout, "paired as %q; credential saved in %s\n", cfg.Name, path)
	} else if cfg.Credential == "" {
		fmt.Fprintln(stderr, "this computer is not paired yet: pass --token from Developer Spaces → Computers → Add computer")
		return 2
	} else if *root != "" || *server != "" || insecureSet {
		_ = saveMachineConfig(path, cfg)
	}
	agent.Credential = cfg.Credential
	agent.Logf = func(format string, a ...any) {
		fmt.Fprintf(stdout, "%s  %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
	}
	fmt.Fprintf(stdout, "sharing %s with %s as %q (%s/%s); press Ctrl+C to stop\n", cfg.Root, cfg.Server, cfg.Name, runtime.GOOS, runtime.GOARCH)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := agent.Run(ctx); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

type machinePairing struct {
	MachineID  string `json:"machine_id"`
	Name       string `json:"name"`
	Credential string `json:"credential"`
}

func pairMachine(server, token string, hello devmachine.Hello, insecureSkipVerify bool) (machinePairing, error) {
	body, _ := json.Marshal(map[string]any{"token": strings.TrimSpace(token), "info": map[string]string{
		"os": hello.OS, "arch": hello.Arch, "hostname": hello.Hostname, "agent_version": hello.AgentVersion, "default_root": hello.DefaultRoot,
	}})
	client := &http.Client{Timeout: 30 * time.Second}
	if insecureSkipVerify {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // explicit opt-in
		client.Transport = transport
	}
	resp, err := client.Post(strings.TrimSuffix(server, "/")+"/gateway/v1/developer-machines/pair", "application/json", bytes.NewReader(body))
	if err != nil {
		return machinePairing{}, err
	}
	defer resp.Body.Close() //nolint:errcheck
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return machinePairing{}, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	var out machinePairing
	if err := json.Unmarshal(data, &out); err != nil || out.Credential == "" {
		return machinePairing{}, errors.New("unexpected answer from the server")
	}
	return out, nil
}
