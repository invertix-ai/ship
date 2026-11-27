package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

// sshSetup holds what `ssh` needs to reach a sandbox through `ship ssh-proxy`.
type sshSetup struct {
	ID         string
	User       string
	KeyFile    string // private key
	KnownHosts string
	Proxy      string // ProxyCommand
}

func (s *sshSetup) options() []string {
	return []string{
		"-i", s.KeyFile,
		"-o", "IdentitiesOnly=yes",
		"-o", "HostKeyAlias=" + s.ID,
		"-o", "UserKnownHostsFile=" + s.KnownHosts,
		"-o", "StrictHostKeyChecking=yes",
		"-o", "ProxyCommand=" + s.Proxy,
		"-o", "ServerAliveInterval=30",
	}
}

// ensureKey returns ~/.ssh/id_ed25519(.pub), generating the pair with ssh-keygen when missing.
func (a *App) ensureKey() (priv, pub string, err error) {
	dir := a.getenv("SHIP_SSH_DIR")
	if dir == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", "", err
		}
		dir = filepath.Join(h, ".ssh")
	}
	priv = filepath.Join(dir, "id_ed25519")
	pub = priv + ".pub"
	if _, err := os.Stat(pub); err == nil {
		return priv, pub, nil
	}
	if _, err := os.Stat(priv); err == nil {
		return "", "", fmt.Errorf("%s exists without %s; recreate it with ssh-keygen -y -f %s > %s", priv, pub, priv, pub)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	a.info("generating an SSH key %s...\n", priv)
	out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "ship", "-f", priv).CombinedOutput()
	if err != nil {
		return "", "", fmt.Errorf("ssh-keygen: %v: %s", err, out)
	}
	return priv, pub, nil
}

// prepareSSH makes sure the sandbox runs, authorizes the key and pins the host key.
func (a *App) prepareSSH(ctx context.Context, c *client.Client, id string) (*sshSetup, error) {
	sb, err := c.GetSandbox(ctx, id)
	if err != nil {
		return nil, err
	}
	if sb.State == api.StateArchived || sb.State == api.StateArchiving {
		a.info("%s is stopped, resuming...\n", id)
		if sb.State == api.StateArchiving {
			if _, err := c.WaitStopped(ctx, id); err != nil {
				return nil, err
			}
		}
		if _, err := c.ResumeSandbox(ctx, id, nil); err != nil {
			return nil, err
		}
	}
	if !sb.State.Live() {
		if _, err := c.WaitReady(ctx, id); err != nil {
			return nil, err
		}
	}
	priv, pub, err := a.ensureKey()
	if err != nil {
		return nil, err
	}
	key, err := os.ReadFile(pub)
	if err != nil {
		return nil, err
	}
	resp, err := c.AddSSHKey(ctx, id, &api.SSHKeyRequest{Key: strings.TrimSpace(string(key))})
	if err != nil {
		return nil, err
	}
	kh := filepath.Join(a.configDir(), "known_hosts")
	if err := writeKnownHost(kh, id, resp.HostKey); err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		self = "ship"
	}
	proxy := shellQuote(self) + " ssh-proxy " + id
	if a.apiURL != DefaultAPIURL {
		proxy = shellQuote(self) + " --api-url " + shellQuote(a.apiURL) + " ssh-proxy " + id
	}
	if a.org != "" {
		proxy = strings.Replace(proxy, " ssh-proxy ", " --org "+shellQuote(a.org)+" ssh-proxy ", 1)
	}
	user := resp.SSHUser
	if user == "" {
		user = "user"
	}
	return &sshSetup{ID: id, User: user, KeyFile: priv, KnownHosts: kh, Proxy: proxy}, nil
}

// writeKnownHost replaces the entry of alias in the known_hosts file.
func writeKnownHost(file, alias, hostKey string) error {
	if hostKey == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	b, _ := os.ReadFile(file)
	var keep []string
	for _, l := range strings.Split(string(b), "\n") {
		if l == "" || strings.HasPrefix(l, alias+" ") {
			continue
		}
		keep = append(keep, l)
	}
	keep = append(keep, alias+" "+strings.TrimSpace(hostKey))
	return os.WriteFile(file, []byte(strings.Join(keep, "\n")+"\n"), 0o600)
}

func (a *App) cmdSSH() *cobra.Command {
	var tty, noTTY, agent bool
	var local, remote, dynamic, opts []string
	cmd := &cobra.Command{
		Use:   "ssh [id] [-- command...]",
		Short: "Open an SSH session (or run a command over SSH)",
		Long: `SSH into a sandbox with your system ssh. Ship authorizes ~/.ssh/id_ed25519.pub (it creates
the key if missing), pins the sandbox host key, and tunnels through the API with
ProxyCommand "ship ssh-proxy <id>", so it works behind any firewall. A stopped sandbox is
resumed first. Put ssh flags of your own after the id (-L, -R, -D, -o, -t, -A).`,
		Example: example("ship ssh sb_f7k2q9hd", `ship ssh sb_f7k2q9hd "cd my-repo && npm test"`,
			"ship ssh sb_f7k2q9hd -- bash -s < ./setup.sh", "ship ssh sb_f7k2q9hd -L 3000:localhost:3000",
			"ship ssh -t sb_f7k2q9hd -- tmux attach"),
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var id string
			var rest []string
			var err error
			if len(args) == 1 && cmd.ArgsLenAtDash() < 0 && looksLikeID(args[0]) {
				id, err = a.sandboxID(args[0])
			} else {
				id, rest, err = a.splitIDAndCommand(args, cmd.ArgsLenAtDash())
			}
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			s, err := a.prepareSSH(cmd.Context(), c, id)
			if err != nil {
				return err
			}
			sshArgs := s.options()
			for _, l := range local {
				sshArgs = append(sshArgs, "-L", l)
			}
			for _, r := range remote {
				sshArgs = append(sshArgs, "-R", r)
			}
			for _, d := range dynamic {
				sshArgs = append(sshArgs, "-D", d)
			}
			for _, o := range opts {
				sshArgs = append(sshArgs, "-o", o)
			}
			if tty {
				sshArgs = append(sshArgs, "-t")
			}
			if noTTY {
				sshArgs = append(sshArgs, "-T")
			}
			if agent {
				sshArgs = append(sshArgs, "-A")
			}
			sshArgs = append(sshArgs, s.User+"@"+id)
			if len(rest) > 0 {
				sshArgs = append(sshArgs, "--", shellJoin(rest))
			}
			return a.runSSH(sshArgs)
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&tty, "tty", "t", false, "force a terminal")
	f.BoolVarP(&noTTY, "no-tty", "T", false, "no terminal")
	f.BoolVarP(&agent, "forward-agent", "A", false, "forward your SSH agent")
	f.StringArrayVarP(&local, "local-forward", "L", nil, "ssh -L [bind:]port:host:hostport")
	f.StringArrayVarP(&remote, "remote-forward", "R", nil, "ssh -R [bind:]port:host:hostport")
	f.StringArrayVarP(&dynamic, "dynamic-forward", "D", nil, "ssh -D [bind:]port (SOCKS)")
	f.StringArrayVarP(&opts, "option", "o", nil, "extra ssh -o option")
	return cmd
}

// runSSH execs the system ssh, wired to this process' terminal, and exits with its code.
func (a *App) runSSH(args []string) error {
	bin, err := exec.LookPath("ssh")
	if err != nil {
		return fmt.Errorf("ssh is not installed (use `ship exec` instead): %w", err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.Stdin, a.Stdout, a.Stderr
	err = cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return exitWith(ee.ExitCode())
	}
	return err
}

func (a *App) cmdSSHProxy() *cobra.Command {
	return &cobra.Command{
		Use:    "ssh-proxy <id>",
		Short:  "Bridge stdin/stdout to the SSH port of a sandbox (used as ssh ProxyCommand)",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithCancel(cmd.Context())
			defer cancel()
			conn, err := c.DialSSHTunnel(ctx, id)
			if err != nil {
				fmt.Fprintf(a.Stderr, "ship ssh-proxy: %v\n", err)
				return exitWith(255)
			}
			defer conn.Close()
			return bridge(ctx, conn, a.Stdin, a.Stdout)
		},
	}
}

// bridge copies in -> conn and conn -> out until either side ends.
func bridge(ctx context.Context, conn net.Conn, in io.Reader, out io.Writer) error {
	done := make(chan error, 2)
	go func() { _, err := io.Copy(conn, in); done <- err }()
	go func() { _, err := io.Copy(out, conn); done <- err }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-done:
		if err == nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
			return nil
		}
		return err
	}
}

func (a *App) cmdSSHConfig() *cobra.Command {
	var alias string
	cmd := &cobra.Command{
		Use:   "ssh-config [id]",
		Short: "Print an ~/.ssh/config block (for VS Code, Cursor, scp, rsync)",
		Long: `Authorize your key on the sandbox and print a Host block for ~/.ssh/config. Then
"ssh ship-<id>", VS Code / Cursor Remote-SSH, scp and rsync work with the plain ssh tools.`,
		Example: example("ship ssh-config sb_f7k2q9hd >> ~/.ssh/config", "ship ssh-config sb_f7k2q9hd --alias devbox",
			"code --remote ssh-remote+ship-sb_f7k2q9hd /home/user"),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			s, err := a.prepareSSH(cmd.Context(), c, id)
			if err != nil {
				return err
			}
			host := alias
			if host == "" {
				host = "ship-" + id
			}
			block := fmt.Sprintf(`Host %s
  HostName %s
  User %s
  IdentityFile %s
  IdentitiesOnly yes
  HostKeyAlias %s
  UserKnownHostsFile %s
  StrictHostKeyChecking yes
  ProxyCommand %s
  ServerAliveInterval 30
`, host, id, s.User, s.KeyFile, id, s.KnownHosts, s.Proxy)
			a.out(map[string]any{"host": host, "id": id, "config": block}, func() { io.WriteString(a.Stdout, block) })
			return nil
		},
	}
	cmd.Flags().StringVar(&alias, "alias", "", "Host name of the block (default ship-<id>)")
	return cmd
}

func (a *App) cmdForward() *cobra.Command {
	var remotePort, localPort int
	var bind string
	cmd := &cobra.Command{
		Use:   "forward [id] --remote <port>",
		Short: "Forward a local port to a port inside the sandbox",
		Long:  "Listen on bind:local and tunnel each connection to 127.0.0.1:remote in the sandbox until Ctrl-C.",
		Example: example("ship forward sb_f7k2q9hd --remote 8080", "ship forward sb_f7k2q9hd --remote 5432 --local 15432",
			"ship forward sb_f7k2q9hd --remote 3000 --bind 0.0.0.0"),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if remotePort == 0 {
				return usagef("--remote is required")
			}
			if localPort == 0 {
				localPort = remotePort
			}
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			ln, err := net.Listen("tcp", net.JoinHostPort(bind, strconv.Itoa(localPort)))
			if err != nil {
				return err
			}
			go func() { <-ctx.Done(); ln.Close() }()
			a.out(map[string]any{"event": "listening", "id": id, "local": ln.Addr().String(), "remotePort": remotePort}, func() {
				a.printf("forwarding %s -> %s:%d (Ctrl-C to stop)\n", ln.Addr(), id, remotePort)
			})
			for {
				lc, err := ln.Accept()
				if err != nil {
					if ctx.Err() != nil {
						return nil
					}
					return err
				}
				go func() {
					defer lc.Close()
					rc, err := c.DialForward(ctx, id, remotePort)
					if err != nil {
						fmt.Fprintf(a.Stderr, "ship forward: %v\n", err)
						return
					}
					defer rc.Close()
					_ = bridge(ctx, rc, lc, lc)
				}()
			}
		},
	}
	cmd.Flags().IntVar(&remotePort, "remote", 0, "port inside the sandbox (required)")
	cmd.Flags().IntVar(&localPort, "local", 0, "local port (default: same as --remote)")
	cmd.Flags().StringVar(&bind, "bind", "127.0.0.1", "local bind address")
	return cmd
}
