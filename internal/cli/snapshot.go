package cli

import (
	"compress/gzip"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

func (a *App) cmdSnapshot() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "snapshot <id> <name>",
		Short: "Save a sandbox as a named snapshot, and manage snapshots",
		Long: `Save the disk of a sandbox under a name; start new sandboxes from it with
"ship new --from <name>". Subcommands manage saved snapshots, share codes, and the automatic
snapshots that Ship takes of every sandbox.`,
		Example: example("ship snapshot sb_f7k2q9hd web-stack", "ship new --from web-stack --count 4",
			"ship snapshot list", "ship snapshot share web-stack", "ship snapshot latest sb_f7k2q9hd",
			"ship snapshot pull snap_123 -o ./restore --path /home/user/project"),
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			r, err := c.SaveSnapshot(cmd.Context(), id, args[1])
			if err != nil {
				return err
			}
			a.out(r, func() {
				a.printf("saving %s from %s (%s); use: ship new --from %s\n", r.Snapshot.Name, id, firstNonEmpty(r.Snapshot.Status, r.Status), r.Snapshot.Name)
			})
			return nil
		},
	}
	simple := func(use, short string, ex string, n int, run func(*cobra.Command, []string) error) *cobra.Command {
		return &cobra.Command{Use: use, Short: short, Example: example(ex), Args: cobra.ExactArgs(n), RunE: run}
	}
	list := &cobra.Command{
		Use: "list", Aliases: []string{"ls"}, Short: "List saved snapshots", Example: example("ship snapshot list", "ship snapshot list --prefix web-"),
		Args: cobra.NoArgs,
	}
	var prefix string
	list.Flags().StringVar(&prefix, "prefix", "", "only names with this prefix")
	list.RunE = func(cmd *cobra.Command, _ []string) error {
		c, err := a.client()
		if err != nil {
			return err
		}
		l, err := c.ListSavedSnapshots(cmd.Context(), prefix)
		if err != nil {
			return err
		}
		a.out(l, func() {
			rows := [][]string{}
			for _, s := range l.Snapshots {
				rows = append(rows, []string{s.Name, s.Status, s.Type, bytesHuman(s.SizeBytes), s.SourceSandboxID, ago(s.CreatedAt)})
			}
			a.table([]string{"NAME", "STATUS", "TYPE", "SIZE", "SOURCE", "CREATED"}, rows)
			a.info("%d of %d included saved snapshots used\n", l.Allowance.Used, l.Allowance.Included)
		})
		return nil
	}
	var rmYes bool
	rm := simple("rm <name>", "Delete a saved snapshot and release its storage", "ship snapshot rm web-stack --yes", 1, func(cmd *cobra.Command, args []string) error {
		if err := a.confirm(rmYes, "Delete saved snapshot "+args[0]+"?"); err != nil {
			return err
		}
		c, err := a.client()
		if err != nil {
			return err
		}
		r, err := c.DeleteSavedSnapshot(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		a.out(r, func() { a.printf("deleted %s\n", args[0]) })
		return nil
	})
	rm.Flags().BoolVarP(&rmYes, "yes", "y", false, "do not ask")
	share := simple("share <name>", "Create a share code (shown once) another account can start from", "ship snapshot share web-stack", 1, func(cmd *cobra.Command, args []string) error {
		c, err := a.client()
		if err != nil {
			return err
		}
		r, err := c.ShareSavedSnapshot(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		a.out(r, func() {
			a.printf("%s\n", r.ShareCode)
			a.info("shown once; the other account runs: ship new --from %s\n", r.ShareCode)
		})
		return nil
	})
	shares := simple("shares <name>", "List the share codes of a saved snapshot", "ship snapshot shares web-stack", 1, func(cmd *cobra.Command, args []string) error {
		c, err := a.client()
		if err != nil {
			return err
		}
		r, err := c.ListSnapshotShares(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		a.out(r, func() {
			rows := [][]string{}
			for _, s := range r.Shares {
				rows = append(rows, []string{s.ID, s.CodePrefix + "...", s.Status, strconv.Itoa(s.UseCount), ago(s.CreatedAt)})
			}
			a.table([]string{"SHARE-ID", "CODE", "STATUS", "USES", "CREATED"}, rows)
		})
		return nil
	})
	unshare := simple("unshare <name> <share-id>", "Revoke a share code", "ship snapshot unshare web-stack shr_123", 2, func(cmd *cobra.Command, args []string) error {
		c, err := a.client()
		if err != nil {
			return err
		}
		r, err := c.RevokeSnapshotShare(cmd.Context(), args[0], args[1])
		if err != nil {
			return err
		}
		a.out(r, func() { a.printf("revoked %s\n", args[1]) })
		return nil
	})
	latest := simple("latest [id]", "Show the newest automatic snapshot of a sandbox", "ship snapshot latest sb_f7k2q9hd", 1, func(cmd *cobra.Command, args []string) error {
		c, id, err := a.clientAndID(args)
		if err != nil {
			return err
		}
		r, err := c.LatestSnapshot(cmd.Context(), id)
		if err != nil {
			return err
		}
		a.out(r, func() {
			if r.Snapshot != nil {
				a.printSnapshots([]api.Snapshot{*r.Snapshot})
			}
		})
		return nil
	})
	latest.Args = cobra.MaximumNArgs(1)
	var treePath string
	var treeLimit int
	tree := simple("tree <snapshot-id>", "List the files of a snapshot", "ship snapshot tree snap_123 --path /home/user/project", 1, func(cmd *cobra.Command, args []string) error {
		c, err := a.client()
		if err != nil {
			return err
		}
		t, err := c.SnapshotTree(cmd.Context(), args[0], treePath, treeLimit)
		if err != nil {
			return err
		}
		a.out(t, func() {
			rows := [][]string{}
			for _, e := range t.Entries {
				rows = append(rows, []string{e.Kind, bytesHuman(e.Size), e.Path})
			}
			a.table([]string{"KIND", "SIZE", "PATH"}, rows)
			a.info("%d files, %s\n", t.FileCount, bytesHuman(t.TotalSizeBytes))
		})
		return nil
	})
	tree.Flags().StringVar(&treePath, "path", "", "folder (default /home/user)")
	tree.Flags().IntVar(&treeLimit, "limit", 0, "max entries")
	var out string
	var paths []string
	var whole bool
	pull := simple("pull <snapshot-id>", "Download a snapshot (or some paths of it) to a local folder",
		"ship snapshot pull snap_123 -o ./restore --path /home/user/project/report", 1, func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if out == "" {
				out = "."
			}
			if len(paths) == 0 {
				art, err := c.DownloadSnapshot(ctx, args[0], whole)
				if err != nil {
					return err
				}
				defer art.Close()
				gz, err := gzip.NewReader(art)
				if err != nil {
					return err
				}
				if err := client.ExtractTar(gz, out); err != nil {
					return err
				}
			}
			for _, p := range paths {
				art, err := c.SnapshotFile(ctx, args[0], p)
				if err != nil {
					return err
				}
				dest := filepath.Join(out, path.Base(p))
				if art.IsTar {
					err = client.ExtractTar(art, dest)
				} else {
					err = writeFile(dest, art)
				}
				art.Close()
				if err != nil {
					return err
				}
			}
			a.out(map[string]any{"event": "pulled", "snapshotId": args[0], "out": out, "paths": paths}, func() { a.printf("pulled %s into %s\n", args[0], out) })
			return nil
		})
	pull.Flags().StringVarP(&out, "out", "o", ".", "local folder")
	pull.Flags().StringArrayVar(&paths, "path", nil, "only this file or folder (repeatable)")
	pull.Flags().BoolVar(&whole, "whole", false, "the whole filesystem, not only /home/user")
	var yes, all bool
	del := &cobra.Command{
		Use: "delete <snapshot-id...>", Short: "Delete automatic snapshots",
		Example: example("ship snapshot delete snap_123 snap_456 --yes", "ship snapshot delete --all sb_f7k2q9hd --yes"),
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := a.confirm(yes, "Delete snapshots "+strings.Join(args, ", ")+"?"); err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			for _, arg := range args {
				var r *api.DeletionResponse
				if all {
					id, err := a.sandboxID(arg)
					if err != nil {
						return err
					}
					r, err = c.DeleteSandboxSnapshots(cmd.Context(), id)
					if err != nil {
						return err
					}
				} else if r, err = c.DeleteSnapshot(cmd.Context(), arg); err != nil {
					return err
				}
				a.out(r, func() { a.printf("deleting %s\n", arg) })
			}
			return nil
		},
	}
	del.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask")
	del.Flags().BoolVar(&all, "all", false, "the arguments are sandbox ids: delete all of their snapshots")
	var noWait bool
	restore := simple("restore <snapshot-id>", "Start a new sandbox from an older automatic snapshot", "ship snapshot restore snap_123", 1, func(cmd *cobra.Command, args []string) error {
		c, err := a.client()
		if err != nil {
			return err
		}
		r, err := c.RestoreSnapshot(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		a.setCurrent(r.Sandbox.ID)
		return a.announce(cmd.Context(), c, []api.Sandbox{r.Sandbox}, !noWait)
	})
	restore.Flags().BoolVar(&noWait, "no-wait", false, "do not wait until ready")
	cmd.AddCommand(list, rm, share, shares, unshare, latest, tree, pull, del, restore)
	return cmd
}

func writeFile(dest string, r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func (a *App) printSnapshots(s []api.Snapshot) {
	rows := [][]string{}
	for _, sn := range s {
		size := ""
		if sn.SizeBytes != nil {
			size = bytesHuman(*sn.SizeBytes)
		}
		rows = append(rows, []string{sn.ID, sn.SandboxID, sn.Kind, sn.Status, size, ago(sn.CreatedAt)})
	}
	a.table([]string{"SNAPSHOT-ID", "SANDBOX", "KIND", "STATUS", "SIZE", "CREATED"}, rows)
}

func (a *App) cmdSnapshots() *cobra.Command {
	var limit int
	var all bool
	cmd := &cobra.Command{
		Use:     "snapshots [id]",
		Short:   "List automatic snapshots (of one sandbox, or of all)",
		Example: example("ship snapshots", "ship snapshots sb_f7k2q9hd --limit 50", "ship snapshots --all --json"),
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			opts := &client.SnapshotListOptions{Limit: limit}
			var snaps []api.Snapshot
			for {
				var l *api.SnapshotList
				if len(args) == 1 {
					id, err := a.sandboxID(args[0])
					if err != nil {
						return err
					}
					l, err = c.SandboxSnapshots(ctx, id, opts)
					if err != nil {
						return err
					}
				} else if l, err = c.ListSnapshots(ctx, opts); err != nil {
					return err
				}
				snaps = append(snaps, l.Snapshots...)
				if !all || !l.PageInfo.HasMore || l.PageInfo.NextCursor == nil {
					break
				}
				opts.Cursor = *l.PageInfo.NextCursor
			}
			a.out(api.SnapshotList{Envelope: api.Envelope{OK: true, Type: "snapshot.list"}, Snapshots: nonNil(snaps)}, func() { a.printSnapshots(snaps) })
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "snapshots per page")
	cmd.Flags().BoolVar(&all, "all", false, "read every page")
	return cmd
}
