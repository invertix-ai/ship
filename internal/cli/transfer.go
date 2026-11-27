package cli

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

const home = "/home/user"

// remotePath makes p absolute under /home/user.
func remotePath(p string) string {
	if p == "" || p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return path.Join(home, p[2:])
	}
	if !strings.HasPrefix(p, "/") {
		return path.Join(home, p)
	}
	return p
}

func excludeFunc(patterns []string) func(string, fs.DirEntry) bool {
	if len(patterns) == 0 {
		return nil
	}
	return func(rel string, d fs.DirEntry) bool {
		for _, p := range patterns {
			if ok, _ := path.Match(p, rel); ok {
				return true
			}
			if ok, _ := path.Match(p, d.Name()); ok {
				return true
			}
		}
		return false
	}
}

func (a *App) cmdPush() *cobra.Command {
	var to string
	var exclude []string
	cmd := &cobra.Command{
		Use:   "push [id] <dir>",
		Short: "Copy a local folder into a sandbox",
		Long:  "Copy a local folder to /home/user/<folder name> (or --to) as one streamed tar archive.",
		Example: example("ship push sb_f7k2q9hd .", "ship push sb_f7k2q9hd ./api --to /srv/api",
			"ship push sb_f7k2q9hd . --exclude node_modules --exclude .git"),
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := args[len(args)-1]
			c, id, err := a.clientAndID(args[:len(args)-1])
			if err != nil {
				return err
			}
			dest, err := a.push(cmd.Context(), c, id, dir, to, exclude)
			if err != nil {
				return err
			}
			a.out(map[string]any{"event": "pushed", "id": id, "source": dir, "path": dest}, func() { a.printf("pushed %s to %s:%s\n", dir, id, dest) })
			return nil
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "destination folder in the sandbox (default /home/user/<dir name>)")
	cmd.Flags().StringArrayVar(&exclude, "exclude", nil, "skip paths matching this glob (name or relative path, repeatable)")
	return cmd
}

func (a *App) push(ctx context.Context, c *client.Client, id, dir, to string, exclude []string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", usagef("%s is not a folder (use ship scp for files)", dir)
	}
	dest := remotePath(to)
	if to == "" {
		dest = path.Join(home, filepath.Base(abs))
	}
	a.info("pushing %s to %s:%s...\n", dir, id, dest)
	return dest, c.UploadDir(ctx, id, abs, dest, &client.UploadOptions{Exclude: excludeFunc(exclude)})
}

func (a *App) cmdScp() *cobra.Command {
	var recursive bool
	cmd := &cobra.Command{
		Use:   "scp <src> <dst>",
		Short: "Copy files between this computer and a sandbox",
		Long: `Copy files. A sandbox path is written <id>:<path> (relative paths are under /home/user).
Folders need -r. A destination that ends with / or is an existing folder receives the source's name.`,
		Example: example("ship scp sb_f7k2q9hd:/home/user/output.zip ./output.zip", "ship scp ./notes.txt sb_f7k2q9hd:",
			"ship scp -r ./my-project sb_f7k2q9hd:/home/user/", "ship scp -r current:results ./results"),
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			srcID, src := splitRemote(args[0])
			dstID, dst := splitRemote(args[1])
			if (srcID == "") == (dstID == "") {
				return usagef("exactly one of src and dst must be a sandbox path (id:path)")
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			if srcID != "" {
				id, err := a.sandboxID(srcID)
				if err != nil {
					return err
				}
				return a.download(ctx, c, id, remotePath(src), dst, recursive)
			}
			id, err := a.sandboxID(dstID)
			if err != nil {
				return err
			}
			return a.upload(ctx, c, id, src, dst, recursive)
		},
	}
	cmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "copy folders")
	return cmd
}

// splitRemote reads "id:path" (a Windows drive letter or ./ path is local).
func splitRemote(s string) (string, string) {
	i := strings.Index(s, ":")
	if i <= 1 || strings.ContainsAny(s[:i], "/\\") {
		return "", s
	}
	return s[:i], s[i+1:]
}

func (a *App) download(ctx context.Context, c *client.Client, id, src, dst string, recursive bool) error {
	info, err := c.StatFile(ctx, id, src)
	if err != nil {
		return err
	}
	local := dst
	if st, err := os.Stat(dst); (err == nil && st.IsDir()) || strings.HasSuffix(dst, string(os.PathSeparator)) {
		local = filepath.Join(dst, path.Base(src))
	}
	if info.IsDir {
		if !recursive {
			return usagef("%s is a folder: use -r", src)
		}
		if err := c.DownloadDir(ctx, id, src, local); err != nil {
			return err
		}
	} else {
		art, err := c.DownloadArtifact(ctx, id, src)
		if err != nil {
			return err
		}
		defer art.Close()
		if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			return err
		}
		f, err := os.Create(local)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, art); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	a.out(map[string]any{"event": "copied", "from": id + ":" + src, "to": local}, func() { a.printf("%s:%s -> %s\n", id, src, local) })
	return nil
}

func (a *App) upload(ctx context.Context, c *client.Client, id, src, dst string, recursive bool) error {
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	remote := remotePath(dst)
	if dst == "" || strings.HasSuffix(dst, "/") {
		remote = path.Join(remote, filepath.Base(src))
	} else if fi, err := c.StatFile(ctx, id, remote); err == nil && fi.IsDir {
		remote = path.Join(remote, filepath.Base(src))
	}
	if st.IsDir() {
		if !recursive {
			return usagef("%s is a folder: use -r", src)
		}
		if err := c.UploadDir(ctx, id, src, remote, nil); err != nil {
			return err
		}
	} else {
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := c.UploadArtifact(ctx, id, remote, f, false); err != nil {
			return err
		}
		if st.Mode()&0o111 != 0 {
			_, _ = c.Chmod(ctx, id, remote, fmt.Sprintf("%04o", st.Mode().Perm()))
		}
	}
	a.out(map[string]any{"event": "copied", "from": src, "to": id + ":" + remote}, func() { a.printf("%s -> %s:%s\n", src, id, remote) })
	return nil
}

func (a *App) cmdRun() *cobra.Command {
	var (
		from, typ, pushDir, cwd, envName string
		envs, exclude                    []string
		timeout                          int
		keep, noEnv                      bool
	)
	cmd := &cobra.Command{
		Use:   "run [flags] -- <command...>",
		Short: "Run one job end to end: create, push, run, print cost, delete",
		Long: `Create a sandbox, optionally push a local folder, run the command with live output, print
the cost, and delete the sandbox (also on Ctrl-C). Exits with the command's exit code.`,
		Example: example("ship run -- uname -a", "ship run --push . -- npm test",
			"ship run --from ci-base --type xlarge --push . --timeout 1800 -- make -j16 test",
			"ship run --push ./api -e NODE_ENV=test --keep -- bun test"),
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			c, err := a.client()
			if err != nil {
				return err
			}
			req := &api.CreateSandboxRequest{From: from, Type: typ, Environment: envName, NoEnv: noEnv, Org: a.org}
			if req.Env, err = parseKV(envs); err != nil {
				return err
			}
			if keep {
				ttl := 15 * 60
				req.TTLSeconds = &ttl
			}
			created, err := c.CreateSandbox(ctx, req)
			if err != nil {
				return err
			}
			id := created.Sandbox.ID
			a.out(sandboxEvent{Event: "created", ID: id, Name: created.Sandbox.Name, State: string(created.Sandbox.State)}, func() {
				a.info("created %s, waiting until ready...\n", id)
			})
			cleanup := func() {
				if keep {
					a.info("kept %s (stops in 15 minutes; ship extend %s to keep it longer)\n", id, id)
					return
				}
				dctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				sb, _ := c.GetSandbox(dctx, id)
				if _, err := c.DeleteSandbox(dctx, id); err != nil {
					fmt.Fprintf(a.Stderr, "ship: could not delete %s: %v\n", id, err)
					return
				}
				cost := 0.0
				if sb != nil {
					cost = sb.Cost.Dollars
				}
				a.out(map[string]any{"event": "deleted", "id": id, "costDollars": cost}, func() {
					a.info("deleted %s, cost %s\n", id, money(cost))
				})
			}
			defer cleanup()
			if _, err := c.WaitReady(ctx, id); err != nil {
				return err
			}
			if pushDir != "" {
				dest, err := a.push(ctx, c, id, pushDir, "", exclude)
				if err != nil {
					return err
				}
				if cwd == "" {
					cwd = dest
				}
			}
			creq := &api.CommandRequest{Command: shellJoin(args), Cwd: cwd, TimeoutSeconds: timeout}
			return a.follow(ctx, c, id, func(ctx context.Context, so, se io.Writer) (*client.RunResult, error) {
				return c.RunCommandResult(ctx, id, creq, so, se)
			})
		},
	}
	f := cmd.Flags()
	f.StringVar(&from, "from", "", "start from a saved snapshot or share code")
	f.StringVar(&typ, "type", "", "machine size: small, default, large, xlarge")
	f.StringVar(&pushDir, "push", "", "copy this local folder to /home/user/<name> first and run there")
	f.StringArrayVar(&exclude, "exclude", nil, "with --push: skip paths matching this glob")
	f.StringVar(&cwd, "cwd", "", "working directory (default: the pushed folder, else /home/user)")
	f.IntVar(&timeout, "timeout", 0, "stop the command after this many seconds (exit 124); 0 = no limit")
	f.StringArrayVarP(&envs, "env", "e", nil, "variable KEY=VALUE (repeatable)")
	f.StringVar(&envName, "environment", "", "environment to start from")
	f.BoolVar(&noEnv, "no-env", false, "inject none of your stored secrets")
	f.BoolVar(&keep, "keep", false, "keep the sandbox (it stops 15 minutes later)")
	return cmd
}
