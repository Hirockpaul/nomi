// Package docker is the development runtime. It shells out to the docker CLI.
//
// SECURITY: containers share the host kernel. This is dev mode for trusted
// agents only, not a strong isolation boundary.
package docker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hirockpaul/nomi/internal/runtime"
)

const (
	netPrefix       = "nomi-net-"
	netLabel        = "nomi.agent-net"
	egressContainer = "nomi-egress"
	egressLabel     = "nomi.egress-image"
	namePrefix      = "nomi-"
	labelKey        = "nomi.managed"
	labelAgent      = "nomi.agent"
)

// runFunc executes docker with args and optional stdin.
type runFunc func(ctx context.Context, stdin []byte, args ...string) (stdout, stderr []byte, err error)

// Docker implements runtime.Runtime.
type Docker struct {
	run      runFunc
	uid, gid int
}

// New returns a Docker runtime using the docker binary in PATH.
func New() *Docker {
	return &Docker{run: execRun, uid: os.Getuid(), gid: os.Getgid()}
}

func execRun(ctx context.Context, stdin []byte, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	err := cmd.Run()
	return out.Bytes(), errb.Bytes(), err
}

func cname(name string) string { return namePrefix + name }

func (d *Docker) Create(ctx context.Context, s runtime.Spec) (runtime.Computer, error) {
	args := d.createArgs(s)
	_, stderr, err := d.run(ctx, nil, args...)
	if err != nil {
		if strings.Contains(string(stderr), "is already in use") {
			return runtime.Computer{}, runtime.ErrExists
		}
		return runtime.Computer{}, dockerErr("create", stderr, err)
	}
	return d.Inspect(ctx, s.Name)
}

// createArgs builds the hardened `docker create` command line.
func (d *Docker) createArgs(s runtime.Spec) []string {
	mem, cpus := s.MemoryMB, s.CPUs
	if mem <= 0 {
		mem = 2048
	}
	if cpus <= 0 {
		cpus = 2
	}
	netArgs := []string{"--network", "none"} // default-deny
	if s.ProxyPort > 0 {
		proxy := fmt.Sprintf("http://%s:%d", egressContainer, s.ProxyPort)
		netArgs = []string{"--network", netPrefix + s.Name}
		for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
			netArgs = append(netArgs, "-e", k+"="+proxy)
		}
		for _, k := range []string{"NO_PROXY", "no_proxy"} {
			netArgs = append(netArgs, "-e", k+"=localhost,127.0.0.1")
		}
	}
	args := []string{
		"create",
		"--name", cname(s.Name),
		"--label", labelKey + "=true",
		"--label", labelAgent + "=" + s.Name,
		"--init",
		"--hostname", cname(s.Name), // stable across recreate/rollback (Chromium locks embed the hostname)
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--pids-limit", "512",
		"--memory", fmt.Sprintf("%dm", mem),
		"--cpus", fmt.Sprint(cpus),
		"--shm-size", "512m",
		"--user", fmt.Sprintf("%d:%d", d.uid, d.gid),
		"--tmpfs", "/tmp:rw,nosuid,size=256m",
		"-v", s.WorkspaceDir + ":/home/agent/workspace",
		"-v", s.BrowserDir + ":/home/agent/browser",
	}
	args = append(args, netArgs...)
	if s.CAFile != "" {
		args = append(args, "-v", s.CAFile+":/etc/nomi-ca/ca.crt:ro")
	}
	return append(args, s.Image)
}

// EnsureEgress makes sure the proxy container exists and runs the current
// image. It starts on the default bridge (its route to the internet) and is
// then attached to every agent network, which are --internal: agent computers
// have no route out except through it.
func (d *Docker) EnsureEgress(ctx context.Context, spec runtime.EgressSpec) error {
	out, stderr, err := d.run(ctx, nil, "image", "inspect", "--format", "{{.Id}}", spec.Image)
	if err != nil {
		return dockerErr("image inspect", stderr, err)
	}
	// The proxy is replaced when its image OR its mounts change.
	sum := sha256.Sum256([]byte(spec.RulesDir + "|" + spec.LogsDir + "|" + spec.SecretsDir))
	imageID := strings.TrimSpace(string(out)) + "+" + hex.EncodeToString(sum[:6])

	created := false
	out, stderr, err = d.run(ctx, nil, "inspect", "--format", "{{.State.Running}} {{index .Config.Labels \""+egressLabel+"\"}}", egressContainer)
	switch {
	case err == nil:
		running, label, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
		if label != imageID { // built from an older image: replace it
			if err := d.simple(ctx, "rm", "-f", egressContainer); err != nil {
				return err
			}
			created = true
		} else if running != "true" {
			if err := d.simple(ctx, "start", egressContainer); err != nil {
				// A stopped proxy can keep a bind mount of a stage directory that
				// was wiped and recreated since (the daemon was restarted), and
				// then never starts again. It holds no state of its own (rules,
				// secrets and logs live on the host), so replace it.
				if err := d.simple(ctx, "rm", "-f", egressContainer); err != nil {
					return err
				}
				created = true
			}
		}
	case isNoSuch(stderr):
		created = true
	default:
		return dockerErr("inspect", stderr, err)
	}
	if created {
		args := []string{"create", "--name", egressContainer,
			"--label", egressLabel + "=" + imageID,
			"--restart", "unless-stopped",
			"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
			"--read-only", "--pids-limit", "512", "--memory", "256m",
			"--user", fmt.Sprintf("%d:%d", d.uid, d.gid),
			"-v", spec.RulesDir + ":/etc/nomi-egress:ro",
			"-v", spec.LogsDir + ":/var/log/nomi-egress",
			// --mount (unlike -v) refuses to create a missing host path, so a
			// wiped stage can never be recreated as root-owned by Docker.
			"--mount", "type=bind,source=" + spec.SecretsDir + ",target=/etc/nomi-secrets,readonly",
			"-e", "NOMI_EGRESS_SECRETS=/etc/nomi-secrets",
			"--entrypoint", "/usr/local/bin/nomi-egress",
			spec.Image}
		if _, stderr, err := d.run(ctx, nil, args...); err != nil {
			return dockerErr("create egress proxy", stderr, err)
		}
		if err := d.simple(ctx, "start", egressContainer); err != nil {
			return err
		}
	}
	// (Re)attach to every agent network; a replaced proxy has lost them.
	out, stderr, err = d.run(ctx, nil, "network", "ls", "-q", "--filter", "label="+netLabel)
	if err != nil {
		return dockerErr("network ls", stderr, err)
	}
	for _, id := range strings.Fields(string(out)) {
		if err := d.connectProxy(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (d *Docker) connectProxy(ctx context.Context, network string) error {
	_, stderr, err := d.run(ctx, nil, "network", "connect", "--alias", egressContainer, network, egressContainer)
	if err != nil && !strings.Contains(string(stderr), "already exists") && !strings.Contains(string(stderr), "already connected") {
		return dockerErr("network connect", stderr, err)
	}
	return nil
}

// AgentNetwork creates the agent's isolated network if needed, attaches the
// proxy to it, and returns its subnet.
func (d *Docker) AgentNetwork(ctx context.Context, name string) (string, error) {
	net := netPrefix + name
	if _, stderr, err := d.run(ctx, nil, "network", "inspect", net); err != nil {
		if !isNoSuch(stderr) {
			return "", dockerErr("network inspect", stderr, err)
		}
		if _, stderr, err := d.run(ctx, nil, "network", "create", "--internal",
			"--label", netLabel+"="+name, net); err != nil && !strings.Contains(string(stderr), "already exists") {
			return "", dockerErr("network create", stderr, err)
		}
	}
	if err := d.connectProxy(ctx, net); err != nil {
		return "", err
	}
	out, stderr, err := d.run(ctx, nil, "network", "inspect", "--format", "{{range .IPAM.Config}}{{.Subnet}} {{end}}", net)
	if err != nil {
		return "", dockerErr("network inspect", stderr, err)
	}
	for _, f := range strings.Fields(string(out)) {
		if !strings.Contains(f, ":") { // first IPv4 subnet
			return f, nil
		}
	}
	return "", fmt.Errorf("network %s has no IPv4 subnet", net)
}

func (d *Docker) Start(ctx context.Context, name string) error {
	return d.simple(ctx, "start", cname(name))
}

func (d *Docker) Stop(ctx context.Context, name string) error {
	return d.simple(ctx, "stop", "-t", "5", cname(name))
}

func (d *Docker) Delete(ctx context.Context, name string) error {
	err := d.simple(ctx, "rm", "-f", cname(name))
	// Best effort: drop the agent's network (the proxy must leave it first).
	net := netPrefix + name
	_, _, _ = d.run(ctx, nil, "network", "disconnect", "-f", net, egressContainer)
	_, _, _ = d.run(ctx, nil, "network", "rm", net)
	return err
}

func (d *Docker) simple(ctx context.Context, args ...string) error {
	_, stderr, err := d.run(ctx, nil, args...)
	if err != nil {
		return dockerErr(args[0], stderr, err)
	}
	return nil
}

type inspected struct {
	Name    string `json:"Name"`
	Created string `json:"Created"`
	State   struct {
		Status string `json:"Status"`
	} `json:"State"`
	Config struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
}

func (d *Docker) Inspect(ctx context.Context, name string) (runtime.Computer, error) {
	items, err := d.inspect(ctx, cname(name))
	if err != nil {
		return runtime.Computer{}, err
	}
	if len(items) == 0 {
		return runtime.Computer{}, runtime.ErrNotFound
	}
	return toComputer(items[0]), nil
}

func (d *Docker) List(ctx context.Context) ([]runtime.Computer, error) {
	out, stderr, err := d.run(ctx, nil, "ps", "-a", "-q", "--filter", "label="+labelKey+"=true")
	if err != nil {
		return nil, dockerErr("ps", stderr, err)
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return nil, nil
	}
	items, err := d.inspect(ctx, ids...)
	if err != nil {
		return nil, err
	}
	res := make([]runtime.Computer, 0, len(items))
	for _, it := range items {
		res = append(res, toComputer(it))
	}
	return res, nil
}

func (d *Docker) inspect(ctx context.Context, targets ...string) ([]inspected, error) {
	out, stderr, err := d.run(ctx, nil, append([]string{"inspect"}, targets...)...)
	if err != nil {
		if isNoSuch(stderr) {
			return nil, runtime.ErrNotFound
		}
		return nil, dockerErr("inspect", stderr, err)
	}
	var items []inspected
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, fmt.Errorf("parse docker inspect: %w", err)
	}
	return items, nil
}

func toComputer(it inspected) runtime.Computer {
	c := runtime.Computer{
		Name:  it.Config.Labels[labelAgent],
		Image: it.Config.Image,
	}
	if c.Name == "" {
		c.Name = strings.TrimPrefix(strings.TrimPrefix(it.Name, "/"), namePrefix)
	}
	c.CreatedAt, _ = time.Parse(time.RFC3339Nano, it.Created)
	switch it.State.Status {
	case "running", "restarting":
		c.State = runtime.StateRunning
	case "created":
		c.State = runtime.StateCreated
	default:
		c.State = runtime.StateStopped
	}
	return c
}

// Capabilities: workspace and browser profile are host bind mounts.
func (d *Docker) Capabilities() runtime.Capabilities { return runtime.Capabilities{HostVolumes: true} }

// Purge has nothing to do: Nomi itself removes the host directories.
func (d *Docker) Purge(context.Context, string) error { return nil }

// snapshotImage is the image tag holding a snapshot of an agent's disk.
func snapshotImage(name, id string) string { return "nomi-ckpt/" + name + ":" + id }

func (d *Docker) Pause(ctx context.Context, name string) error {
	return d.simple(ctx, "pause", cname(name))
}

func (d *Docker) Resume(ctx context.Context, name string) error {
	return d.simple(ctx, "unpause", cname(name))
}

// Snapshot commits the container's writable layer as an image. Bind mounts and
// tmpfs are not part of a commit, which is why Nomi archives them separately.
func (d *Docker) Snapshot(ctx context.Context, name, id string) error {
	// --pause=false: the caller already froze the computer if it was running.
	return d.simple(ctx, "commit", "--pause=false", cname(name), snapshotImage(name, id))
}

func (d *Docker) SnapshotExists(ctx context.Context, name, id string) (bool, error) {
	return d.ImageExists(ctx, snapshotImage(name, id))
}

// DeleteSnapshot untags the snapshot image. -f lets it be removed even when
// the current container was built from it (the container keeps the image data).
func (d *Docker) DeleteSnapshot(ctx context.Context, name, id string) error {
	_, stderr, err := d.run(ctx, nil, "rmi", "-f", snapshotImage(name, id))
	if err != nil {
		if isNoSuch(stderr) {
			return runtime.ErrNoSnapshot
		}
		return dockerErr("rmi", stderr, err)
	}
	return nil
}

// Restore removes the container and recreates it from the snapshot image.
func (d *Docker) Restore(ctx context.Context, spec runtime.Spec, id string) error {
	img := snapshotImage(spec.Name, id)
	ok, err := d.ImageExists(ctx, img)
	if err != nil {
		return err
	}
	if !ok {
		return runtime.ErrNoSnapshot
	}
	if _, stderr, err := d.run(ctx, nil, "rm", "-f", cname(spec.Name)); err != nil && !isNoSuch(stderr) {
		return dockerErr("rm", stderr, err)
	}
	spec.Image = img
	if _, stderr, err := d.run(ctx, nil, d.createArgs(spec)...); err != nil {
		return dockerErr("create", stderr, err)
	}
	return nil
}

// Call runs `nomi-guestd call <method>` in the container; the guest agent is
// reached over a unix socket inside the guest, never over the network.
func (d *Docker) Call(ctx context.Context, name, method string, req []byte) ([]byte, error) {
	stdout, stderr, err := d.run(ctx, req, "exec", "-i", cname(name), "nomi-guestd", "call", method)
	if err == nil {
		return stdout, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 3 {
		// guest returned a non-2xx; its JSON error body is on stdout
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(stdout, &e) == nil && e.Error != "" {
			return nil, &runtime.GuestError{Msg: e.Error}
		}
	}
	if isNoSuch(stderr) {
		return nil, runtime.ErrNotFound
	}
	return nil, dockerErr("exec", stderr, err)
}

func (d *Docker) ImageExists(ctx context.Context, image string) (bool, error) {
	_, stderr, err := d.run(ctx, nil, "image", "inspect", image)
	if err == nil {
		return true, nil
	}
	if isNoSuch(stderr) {
		return false, nil
	}
	return false, dockerErr("image inspect", stderr, err)
}

func isNoSuch(stderr []byte) bool {
	// Docker's wording and capitalisation vary by command and version
	// ("Error: No such object", "error: no such object", "network x not found").
	s := strings.ToLower(string(stderr))
	for _, m := range []string{"no such container", "no such object", "no such image", "no such network", "not found"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

func dockerErr(op string, stderr []byte, err error) error {
	msg := strings.TrimSpace(string(stderr))
	if msg == "" {
		msg = err.Error()
	}
	return fmt.Errorf("docker %s: %s", op, msg)
}

// streamArgs builds the `docker exec` command that bridges the guest's stream
// endpoint to stdin/stdout. No -t: the bytes are binary frames, not a terminal.
func streamArgs(name, path string, q url.Values) []string {
	return []string{"exec", "-i", cname(name), "nomi-guestd", "stream", path, q.Encode()}
}

// readStreamStatus parses the status line nomi-guestd prints before the stream.
func readStreamStatus(br *bufio.Reader) error {
	line, err := br.ReadString('\n')
	if err != nil && line == "" {
		return fmt.Errorf("guest stream helper ended without a status: %w", err)
	}
	line = strings.TrimSpace(line)
	if line == "OK" {
		return nil
	}
	if rest, ok := strings.CutPrefix(line, "ERR "); ok {
		_, msg, _ := strings.Cut(rest, " ")
		return &runtime.GuestError{Msg: msg}
	}
	return fmt.Errorf("unexpected reply from the guest stream helper: %q", line)
}

type execStream struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	once   sync.Once
}

func (s *execStream) Read(p []byte) (int, error)  { return s.stdout.Read(p) }
func (s *execStream) Write(p []byte) (int, error) { return s.stdin.Write(p) }

// Close ends the session: closing stdin makes the helper hang up on the guest,
// which kills the shell. The exec process is killed if it lingers.
func (s *execStream) Close() error {
	s.once.Do(func() {
		_ = s.stdin.Close()
		done := make(chan struct{})
		go func() { _ = s.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = s.cmd.Process.Kill()
			<-done
		}
	})
	return nil
}

// Stream opens a stream to a guest endpoint through `docker exec -i`.
func (d *Docker) Stream(ctx context.Context, name, path string, q url.Values) (io.ReadWriteCloser, error) {
	cmd := exec.CommandContext(ctx, "docker", streamArgs(name, path, q)...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("docker exec: %w", err)
	}
	br := bufio.NewReader(stdout)
	if err := readStreamStatus(br); err != nil {
		_ = stdin.Close()
		_ = cmd.Wait()
		var ge *runtime.GuestError
		if errors.As(err, &ge) {
			return nil, err
		}
		if isNoSuch([]byte(stderr.String())) {
			return nil, runtime.ErrNotFound
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("docker exec: %s", msg)
		}
		return nil, err
	}
	return &execStream{cmd: cmd, stdin: stdin, stdout: br}, nil
}

var memUnits = map[string]float64{
	"B": 1, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12,
	"KIB": 1 << 10, "MIB": 1 << 20, "GIB": 1 << 30, "TIB": 1 << 40,
}

// parseSize parses docker's "34.2MiB" style sizes.
func parseSize(s string) (uint64, bool) {
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && (s[i] == '.' || (s[i] >= '0' && s[i] <= '9')) {
		i++
	}
	if i == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(s[:i], 64)
	mult, ok := memUnits[strings.ToUpper(strings.TrimSpace(s[i:]))]
	if err != nil || !ok {
		return 0, false
	}
	return uint64(v * mult), true
}

// parseStats parses `docker stats --no-stream --format '{{json .}}'` output,
// keeping only agent computers (container names "nomi-<agent>", not the proxy).
func parseStats(out []byte) []runtime.ComputerStats {
	var res []runtime.ComputerStats
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row struct{ Name, CPUPerc, MemUsage string }
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		name, ok := strings.CutPrefix(row.Name, namePrefix)
		if !ok || name == "egress" || name == "" {
			continue
		}
		cpu, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(row.CPUPerc), "%"), 64)
		if err != nil {
			continue
		}
		used, limit, _ := strings.Cut(row.MemUsage, "/")
		mu, ok1 := parseSize(used)
		ml, _ := parseSize(limit)
		if !ok1 {
			continue
		}
		res = append(res, runtime.ComputerStats{Name: name, CPUPercent: cpu, MemBytes: mu, MemLimit: ml})
	}
	return res
}

// Stats reports CPU and memory of running agent computers.
func (d *Docker) Stats(ctx context.Context) ([]runtime.ComputerStats, error) {
	out, stderr, err := d.run(ctx, nil, "stats", "--no-stream", "--format", "{{json .}}")
	if err != nil {
		return nil, dockerErr("stats", stderr, err)
	}
	return parseStats(out), nil
}
