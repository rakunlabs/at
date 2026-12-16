package container

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/creack/pty"
)

// dockerDriver runs sandboxes through the docker CLI of the AT host, so
// whatever DOCKER_HOST / docker context points at (a local, rootless or
// remote daemon) is the backend.
type dockerDriver struct {
	// The daemon's registered runtimes are read once per process and again
	// after a miss at most every minute, so Kata installed later is noticed
	// without asking the daemon on every page load.
	runtimeMu      sync.Mutex
	runtimeChecked time.Time
	runtimes       isolationRuntimes
}

// NewDockerDriver returns the Docker CLI driver.
func NewDockerDriver() Driver {
	return newDockerDriver()
}

func newDockerDriver() *dockerDriver {
	return &dockerDriver{}
}

func (d *dockerDriver) Name() string { return "docker" }

// errDockerMissing is reported instead of exec's "executable file not found"
// when the server has no docker CLI, so the page can say what to do.
var errDockerMissing = errors.New("docker is not available on this server (no docker command on its PATH); install Docker on the AT host, switch the sandbox backend in Settings → System, or create a space on your own computer")

// dockerAvailable reports whether the docker CLI can be found. It is checked
// on every use rather than once, so installing Docker later needs no restart.
func dockerAvailable() error {
	if _, err := exec.LookPath("docker"); err != nil {
		return errDockerMissing
	}
	return nil
}

// dockerError maps a failure to start the docker CLI to errDockerMissing.
func dockerError(err error) error {
	if errors.Is(err, exec.ErrNotFound) {
		return errDockerMissing
	}
	return err
}

func (d *dockerDriver) Capabilities() RuntimeCapabilities {
	if err := dockerAvailable(); err != nil {
		return RuntimeCapabilities{Backend: "docker", Unavailable: true, Notice: err.Error(),
			MicroVMNotice: err.Error(), SysboxNotice: err.Error()}
	}
	rt := d.isolationRuntimes(context.Background())
	return RuntimeCapabilities{Backend: "docker", PreservesRootOnStop: true, PersistentHome: true, FileHelperPath: "/usr/local/bin/at-devfs",
		MicroVMRuntime: rt.kata, MicroVMNotice: rt.kataNotice, SysboxRuntime: rt.sysbox, SysboxNotice: rt.sysboxNotice}
}

type isolationRuntimes struct {
	kata, kataNotice, sysbox, sysboxNotice string
}

// isolationRuntimes reports the Kata and Sysbox runtimes the daemon has, or
// why each is missing. `docker info` lists daemon.json runtimes; the Kata
// containerd shim name (io.containerd.kata.v2) is usable without registration
// when the shim binary is on the daemon host's PATH, which only that host can
// tell, so it is accepted when the shim is found locally (the common
// local-daemon case). Sysbox always registers itself in daemon.json.
//
// Results are cached; a miss is re-checked at most once a minute, so a runtime
// installed later is noticed without asking the daemon on every page load.
func (d *dockerDriver) isolationRuntimes(ctx context.Context) isolationRuntimes {
	d.runtimeMu.Lock()
	defer d.runtimeMu.Unlock()
	complete := d.runtimes.kata != "" && d.runtimes.sysbox != ""
	if !d.runtimeChecked.IsZero() && (complete || time.Since(d.runtimeChecked) < time.Minute) {
		return d.runtimes
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	d.runtimeChecked = time.Now()
	var rt isolationRuntimes
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{json .Runtimes}}").Output()
	if err != nil {
		rt.kataNotice = "Could not ask the Docker daemon which runtimes it has."
		rt.sysboxNotice = rt.kataNotice
		d.runtimes = rt
		return rt
	}
	var runtimes map[string]json.RawMessage
	_ = json.Unmarshal(out, &runtimes)

	for _, name := range KataRuntimeNames {
		if _, ok := runtimes[name]; ok {
			rt.kata = name
			break
		}
	}
	if rt.kata == "" {
		if _, err := exec.LookPath("containerd-shim-kata-v2"); err == nil {
			if _, statErr := os.Stat("/dev/kvm"); statErr == nil {
				rt.kata = "io.containerd.kata.v2"
			} else {
				rt.kataNotice = "Kata Containers is installed but /dev/kvm is missing; microVMs need hardware virtualization (nested virtualization on a cloud VM)."
			}
		} else {
			rt.kataNotice = "Kata Containers is not installed on the Docker host. Install it and register the runtime to give each space its own kernel."
		}
	}

	if _, ok := runtimes[SysboxRuntime]; ok {
		rt.sysbox = SysboxRuntime
	} else {
		rt.sysboxNotice = "Sysbox is not installed on the Docker host. Install it (it registers the sysbox-runc runtime) to run Docker inside spaces without hardware virtualization."
	}
	d.runtimes = rt
	return rt
}

// dockerInsideArgs prepares the sandbox for its own dockerd. With Kata it also
// widens capabilities and profiles, which apply to the guest kernel. Sysbox
// already gives root full capabilities inside the container's user namespace
// and ignores AppArmor and custom seccomp profiles, so it only needs the
// volume; adding the Kata flags there would be refused or meaningless.
func dockerInsideArgs(scope, runtime string) []string {
	args := []string{"-v", dockerEngineVolumeName(scope) + ":/var/lib/docker"}
	if runtime == SysboxRuntime {
		return args
	}
	args = append(args, "--cgroupns", "private", "--security-opt", "seccomp=unconfined", "--security-opt", "apparmor=unconfined")
	for _, capability := range DockerDaemonCapabilities {
		args = append(args, "--cap-add", capability)
	}
	return args
}

func validCapabilityName(name string) bool {
	if name == "" || strings.EqualFold(name, "ALL") {
		return false
	}
	for _, r := range name {
		if (r < 'A' || r > 'Z') && r != '_' {
			return false
		}
	}
	return true
}

func scopeHash(scope string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(scope)))[:20]
}

func dockerContainerName(scope string) string { return "at-scope-" + scopeHash(scope) }
func dockerVolumeName(scope string) string    { return "at-space-" + scopeHash(scope) }
func dockerHomeVolumeName(scope string) string {
	return "at-home-" + scopeHash(scope)
}
func dockerEngineVolumeName(scope string) string { return "at-docker-" + scopeHash(scope) }

// dockerConfigLabel records the configuration a container was created with,
// so a leftover container is resumed only when nothing has changed since.
func dockerConfigLabel(cfg Config) string {
	encoded, _ := json.Marshal(cfg)
	sum := sha256.Sum256(encoded)
	return fmt.Sprintf("%x", sum[:8])
}

func (d *dockerDriver) Create(ctx context.Context, scope string, cfg Config) (string, error) {
	if err := dockerAvailable(); err != nil {
		return "", err
	}
	image := cfg.Image
	if image == "" {
		image = DefaultConfig().Image
	}
	if strings.HasPrefix(image, "-") || strings.ContainsAny(image, " \t\r\n") {
		return "", fmt.Errorf("invalid image reference %q", image)
	}
	if cfg.Runtime != "" && !IsIsolatingRuntime(cfg.Runtime) {
		switch cfg.Runtime {
		case MissingVMRuntime:
			return "", errors.New("this space uses microVM isolation, but the Docker host has no Kata Containers runtime; install it or switch the space back to container isolation")
		case MissingSysboxRuntime:
			return "", errors.New("this space uses Sysbox isolation, but the Docker host has no sysbox-runc runtime; install Sysbox or switch the space back to container isolation")
		}
		return "", fmt.Errorf("unsupported container runtime %q", cfg.Runtime)
	}
	if cfg.DockerInside && !IsIsolatingRuntime(cfg.Runtime) {
		return "", errors.New("docker inside a space needs microVM (Kata) or Sysbox isolation")
	}

	if cfg.PreferRootless && cfg.Runtime == "" {
		// Rootless Docker is recommended, not required: a rootful daemon still
		// gets the dropped capabilities, no-new-privileges and quotas below.
		rootless, err := dockerIsRootless(ctx)
		switch {
		case err != nil:
			slog.Warn("container: could not determine whether docker is rootless", "scope", scope, "error", err.Error())
		case !rootless:
			slog.Warn("container: docker is not running in rootless mode; continuing with a rootful daemon (rootless Docker is recommended for stronger isolation)", "scope", scope)
		}
	}

	name := dockerContainerName(scope)
	configLabel := dockerConfigLabel(cfg)
	args := []string{
		"run", "-d",
		"--name", name,
		"--label", "at.scope.hash=" + scopeHash(scope),
		"--label", "at.managed=true",
		"--label", "at.config=" + configLabel,
	}
	if cfg.Runtime != "" {
		args = append(args, "--runtime", cfg.Runtime)
	}
	sysbox := cfg.Runtime == SysboxRuntime
	if !sysbox {
		// Sysbox always runs root in its own user namespace with every
		// capability scoped to it; by default it ignores the capability list
		// anyway, and when configured to honour it, dropping them would break
		// the system software (dockerd) it exists to run.
		args = append(args, "--cap-drop", "ALL")
	}
	if cfg.DockerInside {
		// dockerd starts containers itself, and setuid binaries inside them
		// must work; the guest kernel (Kata) or the user namespace (Sysbox)
		// is the boundary here.
		args = append(args, dockerInsideArgs(scope, cfg.Runtime)...)
	} else {
		args = append(args, "--security-opt", "no-new-privileges")
	}
	for _, capability := range cfg.CapAdd {
		if !validCapabilityName(capability) {
			return "", fmt.Errorf("invalid capability %q", capability)
		}
		if !sysbox {
			args = append(args, "--cap-add", capability)
		}
	}
	pids := cfg.PidsLimit
	if pids <= 0 {
		pids = 256
	}
	args = append(args, "--pids-limit", fmt.Sprintf("%d", pids))

	// Resource limits
	if cfg.CPU != "" {
		args = append(args, "--cpus", cfg.CPU)
	}
	if cfg.Memory != "" {
		args = append(args, "--memory", cfg.Memory)
	}

	// Network
	if !cfg.Network {
		args = append(args, "--network", "none")
	}
	if cfg.ReadOnlyRoot {
		args = append(args, "--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,size=256m")
	}

	// Docker-managed volumes avoid caller-selected host mounts. Developer spaces
	// keep theirs across idle container removal; transient scopes get tmpfs.
	if cfg.PersistentVolume {
		args = append(args, "-v", dockerVolumeName(scope)+":/workspace")
	} else {
		tmpfs := "/workspace:rw,nosuid,nodev"
		if cfg.DiskLimitBytes > 0 {
			tmpfs += fmt.Sprintf(",size=%d", cfg.DiskLimitBytes)
		}
		args = append(args, "--tmpfs", tmpfs)
	}
	if cfg.HomeScope != "" {
		if !ValidHomePath(cfg.HomePath) {
			return "", fmt.Errorf("invalid home path %q", cfg.HomePath)
		}
		args = append(args, "-v", dockerHomeVolumeName(cfg.HomeScope)+":"+cfg.HomePath, "-e", "HOME="+cfg.HomePath)
	}

	if cfg.KeepAlive {
		// Stock images exit at once under -d (debian's default command is an
		// interactive bash); every command reaches the container through exec.
		args = append(args, "--entrypoint", "sleep", image, "infinity")
	} else {
		args = append(args, image)
	}

	run := func() (string, string, error) {
		cmd := exec.CommandContext(ctx, "docker", args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}

	stdout, stderr, err := run()
	if err != nil && strings.Contains(stderr, "Conflict") {
		// The scope already has a container: a stopped one kept on purpose, or
		// a leftover from an earlier process. Resume it only when it was created
		// with this exact configuration; otherwise a change (a new image, other
		// limits) would be ignored until someone removed it by hand.
		var existing bytes.Buffer
		inspect := exec.CommandContext(ctx, "docker", "inspect", "-f", `{{.Id}} {{index .Config.Labels "at.config"}}`, name)
		inspect.Stdout = &existing
		if inspect.Run() == nil {
			id, existingLabel, _ := strings.Cut(strings.TrimSpace(existing.String()), " ")
			if existingLabel == configLabel && exec.CommandContext(ctx, "docker", "start", name).Run() == nil {
				d.allowPackageInstalls(ctx, id)
				return id, nil
			}
			_ = d.Remove(ctx, name)
			stdout, stderr, err = run()
		}
	}
	if err != nil {
		return "", fmt.Errorf("docker run: %s: %w", strings.TrimSpace(stderr), err)
	}
	id := strings.TrimSpace(stdout)
	d.allowPackageInstalls(ctx, id)
	return id, nil
}

// aptSandboxConfig lets apt run inside a container whose capabilities are
// all dropped (sandboxes that do not opt into PackageManagerCapabilities).
// apt normally downloads as the unprivileged `_apt` user, and switching to it
// needs CAP_SETUID; without it the download dies with "Method http has died
// unexpectedly". Downloading as root inside the sandbox is the same trust
// level as the shell the user already has. apk and dnf need no equivalent.
const aptSandboxConfig = `if [ -d /etc/apt/apt.conf.d ]; then printf 'APT::Sandbox::User "root";\n' > /etc/apt/apt.conf.d/99at-sandbox; fi`

func (d *dockerDriver) allowPackageInstalls(ctx context.Context, handle string) {
	output, err := exec.CommandContext(ctx, "docker", "exec", "-u", "0", handle, "sh", "-c", aptSandboxConfig).CombinedOutput()
	if err != nil {
		slog.Warn("container: could not configure apt for the sandbox", "container_id", shortHandle(handle), "error", strings.TrimSpace(string(output)))
	}
}

func (d *dockerDriver) Running(ctx context.Context, handle string) bool {
	out, err := exec.CommandContext(ctx, "docker", "inspect", "-f", "{{.State.Running}}", handle).Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == "true"
}

func (d *dockerDriver) Exec(ctx context.Context, handle string, req ExecRequest) (int, error) {
	if len(req.Argv) == 0 {
		return -1, errors.New("command is required")
	}
	args := []string{"exec"}
	if req.Stdin != nil {
		args = append(args, "-i")
	}
	for key, value := range req.Env {
		args = append(args, "-e", key+"="+value)
	}
	if req.WorkDir != "" {
		args = append(args, "-w", req.WorkDir)
	}
	args = append(args, handle)
	args = append(args, req.Argv...)
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = req.Stdin
	cmd.Stdout = req.Stdout
	cmd.Stderr = req.Stderr
	// A non-file Stdin (an io.Pipe for long-lived processes) is copied by a
	// goroutine that Wait would otherwise wait on forever after a cancel, so
	// a cancelled command never returned and its sandbox use never ended.
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return -1, fmt.Errorf("docker exec: %w", dockerError(err))
	}
	return 0, nil
}

func (d *dockerDriver) Attach(ctx context.Context, handle string, workDir string, cols, rows uint16) (Terminal, error) {
	if err := dockerAvailable(); err != nil {
		return nil, err
	}
	// Prefer bash, but a shell must open in images that ship only sh (alpine).
	cmd := exec.CommandContext(ctx, "docker", "exec", "-it", "-w", workDir, handle,
		"sh", "-c", "if command -v bash >/dev/null 2>&1; then exec bash -l; fi; exec sh -l")
	file, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		return nil, fmt.Errorf("attach container shell: %w", err)
	}
	return &ptyTerminal{file: file, cmd: cmd}, nil
}

// Platform reads the platform of the image the container runs, which is what
// decides which helper binary can execute inside it.
func (d *dockerDriver) Platform(ctx context.Context, handle string) (string, error) {
	imageID, err := exec.CommandContext(ctx, "docker", "inspect", "-f", "{{.Image}}", handle).Output()
	if err != nil {
		return "", fmt.Errorf("inspect container image: %w", err)
	}
	out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "-f",
		"{{.Os}}/{{.Architecture}}{{if .Variant}}/{{.Variant}}{{end}}", strings.TrimSpace(string(imageID))).Output()
	if err != nil {
		return "", fmt.Errorf("inspect image platform: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// InstallFile streams a one-file tar archive through `docker cp`, which needs
// nothing inside the container (no shell, no tar) and creates missing parent
// directories itself.
func (d *dockerDriver) InstallFile(ctx context.Context, handle, dest string, data []byte, mode fs.FileMode) error {
	if !path.IsAbs(dest) || path.Clean(dest) != dest || dest == "/" {
		return fmt.Errorf("install path must be a clean absolute file path: %q", dest)
	}
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	if err := tw.WriteHeader(&tar.Header{
		Name:     strings.TrimPrefix(dest, "/"),
		Mode:     int64(mode.Perm()),
		Size:     int64(len(data)),
		ModTime:  time.Now(),
		Typeflag: tar.TypeReg,
	}); err != nil {
		return err
	}
	if _, err := tw.Write(data); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "docker", "cp", "-", handle+":/")
	cmd.Stdin = &archive
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("copy file into container: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}

func (d *dockerDriver) Stop(ctx context.Context, handle string) error {
	if dockerAvailable() != nil {
		return nil // no docker CLI: nothing this server started can be running
	}
	output, err := exec.CommandContext(ctx, "docker", "stop", "-t", "5", handle).CombinedOutput()
	if err != nil && !strings.Contains(string(output), "No such container") {
		return fmt.Errorf("stop managed container: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}

func (d *dockerDriver) Remove(ctx context.Context, handle string) error {
	if dockerAvailable() != nil {
		return nil
	}
	output, err := exec.CommandContext(ctx, "docker", "rm", "-f", handle).CombinedOutput()
	if err != nil && !strings.Contains(string(output), "No such container") {
		return fmt.Errorf("remove managed container: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}

func (d *dockerDriver) StopScope(ctx context.Context, scope string) error {
	return d.Stop(ctx, dockerContainerName(scope))
}

func (d *dockerDriver) Purge(ctx context.Context, scope string) error {
	if dockerAvailable() != nil {
		return nil
	}
	if err := d.Remove(ctx, dockerContainerName(scope)); err != nil {
		return err
	}
	if output, err := exec.CommandContext(ctx, "docker", "volume", "rm", dockerVolumeName(scope)).CombinedOutput(); err != nil && !strings.Contains(string(output), "No such volume") {
		return fmt.Errorf("remove managed volume: %s: %w", strings.TrimSpace(string(output)), err)
	}
	if output, err := exec.CommandContext(ctx, "docker", "volume", "rm", dockerEngineVolumeName(scope)).CombinedOutput(); err != nil && !strings.Contains(string(output), "No such volume") {
		return fmt.Errorf("remove docker engine volume: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}

// RemoveHome removes every sandbox mounting the home volume (a volume in use
// cannot be removed), then the volume.
func (d *dockerDriver) RemoveHome(ctx context.Context, homeScope string) error {
	volume := dockerHomeVolumeName(homeScope)
	if dockerAvailable() != nil {
		return nil
	}
	out, err := exec.CommandContext(ctx, "docker", "ps", "-aq", "--filter", "label=at.managed=true", "--filter", "volume="+volume).Output()
	if err != nil {
		return fmt.Errorf("list containers using the home: %w", err)
	}
	for _, id := range strings.Fields(string(out)) {
		if err := d.Remove(ctx, id); err != nil {
			return err
		}
	}
	if output, err := exec.CommandContext(ctx, "docker", "volume", "rm", volume).CombinedOutput(); err != nil && !strings.Contains(string(output), "No such volume") {
		return fmt.Errorf("remove home volume: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}

func dockerIsRootless(ctx context.Context) (bool, error) {
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{json .SecurityOptions}}").CombinedOutput()
	if err != nil {
		return false, fmt.Errorf("inspect docker security options: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return strings.Contains(strings.ToLower(string(out)), "rootless"), nil
}

// ptyTerminal is a Terminal backed by a local PTY driving a CLI process.
type ptyTerminal struct {
	file *os.File
	cmd  *exec.Cmd
	once sync.Once
	err  error
}

func (t *ptyTerminal) Read(p []byte) (int, error)  { return t.file.Read(p) }
func (t *ptyTerminal) Write(p []byte) (int, error) { return t.file.Write(p) }

func (t *ptyTerminal) Resize(cols, rows uint16) error {
	return pty.Setsize(t.file, &pty.Winsize{Cols: cols, Rows: rows})
}

func (t *ptyTerminal) Close() error {
	t.once.Do(func() {
		_ = t.file.Close()
		if t.cmd.Process != nil {
			_ = t.cmd.Process.Kill()
		}
		t.err = t.cmd.Wait()
	})
	return t.err
}
