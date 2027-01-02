package cli

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/AvogadroSG1/instill/internal/instill"
	"github.com/spf13/cobra"
)

func newLibraryCommand(cfg commandConfig) *cobra.Command {
	command := &cobra.Command{
		Use:   "library",
		Short: "Manage the typed instill library catalogs",
	}
	command.AddCommand(newLibraryScanCommand(cfg))
	command.AddCommand(newLibraryAddCommand(cfg))
	command.AddCommand(newLibraryShowCommand(cfg))
	command.AddCommand(newLibraryUpdateCommand(cfg))
	return command
}

func newLibraryScanCommand(cfg commandConfig) *cobra.Command {
	var typ instill.LibraryType
	command := &cobra.Command{
		Use:   "scan",
		Short: "Scan the configured library and rebuild catalog CSVs",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			libraryPath, err := instill.ResolveLibraryPath(instill.ConfigResolverOptions{
				Stdin:  cfg.stdin,
				Stderr: cfg.stderr,
			})
			if err != nil {
				return err
			}

			if typ != "" {
				return instill.ScanLibraryType(libraryPath, typ, cfg.stdout)
			}
			return instill.ScanLibrary(libraryPath, cfg.stdout)
		},
	}
	command.Flags().Var(newLibraryTypeValue(&typ), "type", "catalog type to scan")
	return command
}

func newLibraryAddCommand(cfg commandConfig) *cobra.Command {
	var entry instill.CatalogEntry
	var repository string
	var ref string
	var localPath string
	var defaultEnabled bool
	command := &cobra.Command{
		Use:   "add",
		Short: "Add a catalog entry to the configured library",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("default-enabled") {
				if entry.Type != instill.LibraryTypeMCP {
					return instill.NewExitError(instill.ExitGeneral, "error: --default-enabled is only supported for mcp")
				}
				entry.DefaultEnabled = &defaultEnabled
			}
			if localPath != "" && repository != "" {
				return instill.NewExitError(instill.ExitGeneral, "error: --local-path cannot be used with --repository")
			}
			if localPath != "" && entry.Path != "" {
				return instill.NewExitError(instill.ExitGeneral, "error: --local-path cannot be used with --path")
			}
			if repository == "" && localPath == "" && entry.Name == "" {
				return instill.NewExitError(instill.ExitGeneral, "error: required flag(s) \"name\" not set")
			}
			libraryPath, err := instill.ResolveLibraryPath(instill.ConfigResolverOptions{
				Stdin:  cfg.stdin,
				Stderr: cfg.stderr,
			})
			if err != nil {
				return err
			}

			if repository != "" {
				if entry.Type != instill.LibraryTypeSkill && entry.Type != instill.LibraryTypePlugin {
					return instill.NewExitError(instill.ExitGeneral, "error: --repository is only supported for skills and plugins")
				}
				if entry.Name != "" {
					return instill.NewExitError(instill.ExitGeneral, "error: --name is not used with --repository")
				}
				if entry.Type == instill.LibraryTypePlugin {
					return instill.AddRemotePluginWithOptions(cmd.Context(), libraryPath, repository, cfg.runner, instill.RemotePluginOptions{Path: entry.Path, Ref: ref})
				}
				return instill.AddRemoteSkillWithOptions(cmd.Context(), libraryPath, repository, cfg.runner, instill.RemoteSkillOptions{Path: entry.Path, Ref: ref})
			}
			if localPath != "" {
				return instill.AddLocalCatalogEntry(cmd.Context(), libraryPath, entry, localPath)
			}
			return instill.AddCatalogEntry(libraryPath, entry)
		},
	}

	command.Flags().Var(newLibraryTypeValue(&entry.Type), "type", "catalog type: skill, plugin, mcp, or instruction")
	command.Flags().StringVar(&entry.Name, "name", "", "entry name")
	command.Flags().StringVar(&entry.Category, "category", "", "skill or plugin category")
	command.Flags().StringVar(&entry.Path, "path", "", "relative content path")
	command.Flags().StringVar(&entry.Transport, "transport", "", "mcp transport")
	command.Flags().StringVar(&entry.Command, "command", "", "mcp command")
	command.Flags().StringSliceVar(&entry.Args, "args", nil, "mcp command arguments")
	command.Flags().StringVar(&entry.URL, "url", "", "mcp url")
	command.Flags().StringSliceVar(&entry.Env, "env", nil, "mcp environment entries")
	command.Flags().StringSliceVar(&entry.Headers, "headers", nil, "mcp HTTP header entries")
	command.Flags().BoolVar(&defaultEnabled, "default-enabled", false, "initial MCP enabled state; existing server choices are preserved")
	command.Flags().StringVar(&entry.ApplyTo, "apply-to", "", "instruction apply_to glob")
	command.Flags().StringVar(&entry.Description, "description", "", "entry description")
	command.Flags().StringVar(&repository, "repository", "", "Git owner/repo or Git URL for a remote skill or plugin")
	command.Flags().StringVar(&ref, "ref", "", "branch, tag, or 40-character commit SHA to pin (default: repository HEAD)")
	command.Flags().StringVar(&localPath, "local-path", "", "external local directory path for a skill or plugin")
	_ = command.MarkFlagRequired("type")
	command.AddCommand(newLibraryAddSkillRepoCommand(cfg))
	command.AddCommand(newLibraryAddPluginMarketplaceCommand(cfg))

	return command
}

func newLibraryUpdateCommand(cfg commandConfig) *cobra.Command {
	var typ instill.LibraryType
	var name, ref string
	var all, dryRun, yes, acceptMove bool
	command := &cobra.Command{
		Use:   "update",
		Short: "Refresh a remote skill or plugin default-branch commit pin",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			libraryPath, err := instill.ResolveLibraryPath(instill.ConfigResolverOptions{Stdin: cfg.stdin, Stderr: cfg.stderr})
			if err != nil {
				return err
			}
			options := instill.UpdateOptions{Ref: ref, DryRun: dryRun, Yes: yes, AcceptMove: acceptMove}
			confirm, err := updateConfirm(cfg, options)
			if err != nil {
				return err
			}
			if all {
				return instill.UpdateAllLibrary(cmd.Context(), libraryPath, cfg.runner, options, confirm, cfg.stdout)
			}
			if typ == "" {
				return instill.NewExitError(instill.ExitGeneral, "error: required flag(s) \"type\" not set")
			}
			if name == "" {
				return instill.NewExitError(instill.ExitGeneral, "error: required flag(s) \"name\" not set")
			}
			switch typ {
			case instill.LibraryTypeSkill:
				return instill.UpdateRemoteSkillWithOptions(cmd.Context(), libraryPath, name, cfg.runner, options, confirm)
			case instill.LibraryTypePlugin:
				return instill.UpdateRemotePluginWithOptions(cmd.Context(), libraryPath, name, cfg.runner, options, confirm)
			default:
				return instill.NewExitError(instill.ExitGeneral, "error: update --type is only supported for skills and plugins; refresh plugin marketplaces with 'instill library update plugin-marketplace <name>'")
			}
		},
	}
	command.Flags().Var(newLibraryTypeValue(&typ), "type", "catalog type: skill or plugin")
	command.Flags().StringVar(&name, "name", "", "remote skill or plugin name")
	command.Flags().StringVar(&ref, "ref", "", "branch, tag, or 40-character commit SHA to resolve instead of the default branch")
	command.Flags().BoolVar(&all, "all", false, "refresh every eligible remote source")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "show the diff-review summary without changing the catalog")
	command.Flags().BoolVar(&yes, "yes", false, "accept pin changes without prompting")
	command.Flags().BoolVar(&acceptMove, "accept-move", false, "accept a package subpath move")
	// --type/--name are validated in RunE only when --all is absent, so
	// `library update --all` reaches UpdateAllLibrary.
	command.AddCommand(newLibraryUpdatePluginMarketplaceCommand(cfg))
	command.AddCommand(newLibraryUpdateSkillRepoCommand(cfg))
	return command
}

// updateConfirm builds the confirmation callback for a gated update.
// --yes accepts unconditionally; a TTY prompts "Update Library pin? [y/N]"
// after printing the summary; a non-TTY without --yes returns a nil
// confirm so the library fails cleanly naming --yes. When neither stdin
// nor an isTTY probe is configured (legacy callers), accept unprompted.
func updateConfirm(cfg commandConfig, options instill.UpdateOptions) (instill.ConfirmUpdate, error) {
	if options.DryRun {
		return func(summary string) (bool, error) {
			if _, err := fmt.Fprintln(cfg.stdout, summary); err != nil {
				return false, instill.NewExitError(instill.ExitFilesystem, "error: cannot write output: "+err.Error())
			}
			return true, nil
		}, nil
	}
	if options.Yes {
		return func(string) (bool, error) { return true, nil }, nil
	}
	if cfg.stdin == nil && cfg.isTTY == nil {
		return func(string) (bool, error) { return true, nil }, nil
	}
	isTTY := cfg.isTTY
	if isTTY == nil {
		isTTY = instill.IsTerminal
	}
	if cfg.stdin == nil || !isTTY(cfg.stdin) {
		return nil, nil
	}
	return func(summary string) (bool, error) {
		if _, err := fmt.Fprintln(cfg.stdout, summary); err != nil {
			return false, instill.NewExitError(instill.ExitFilesystem, "error: cannot write output: "+err.Error())
		}
		if _, err := fmt.Fprint(cfg.stdout, "Update Library pin? [y/N] "); err != nil {
			return false, instill.NewExitError(instill.ExitFilesystem, "error: cannot write output: "+err.Error())
		}
		line, err := bufio.NewReader(cfg.stdin).ReadString('\n')
		if err != nil && err != io.EOF {
			return false, instill.NewExitError(instill.ExitGeneral, "error: cannot read confirmation: "+err.Error())
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return true, nil
		default:
			return false, nil
		}
	}, nil
}

func newLibraryAddPluginMarketplaceCommand(cfg commandConfig) *cobra.Command {
	var format string
	command := &cobra.Command{
		Use:   "plugin-marketplace <owner/repo>",
		Short: "Download a GitHub Claude or Codex plugin marketplace into the library",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			libraryPath, err := instill.ResolveLibraryPath(instill.ConfigResolverOptions{Stdin: cfg.stdin, Stderr: cfg.stderr})
			if err != nil {
				return err
			}
			return instill.AddPluginMarketplace(cmd.Context(), instill.PluginMarketplaceOptions{
				LibraryPath: libraryPath,
				Repository:  args[0],
				Format:      instill.PluginMarketplaceFormat(format),
				Runner:      cfg.runner,
				Stdout:      cfg.stdout,
			})
		},
	}
	command.Flags().StringVar(
		&format,
		"format",
		"",
		"marketplace format: claude or codex; required if both are present",
	)
	return command
}

func newLibraryAddSkillRepoCommand(cfg commandConfig) *cobra.Command {
	var options instill.SkillRepoOptions
	command := &cobra.Command{
		Use:   "skill-repo <repository>",
		Short: "Discover every skill in a Git repository and add them to the library",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			libraryPath, err := instill.ResolveLibraryPath(instill.ConfigResolverOptions{Stdin: cfg.stdin, Stderr: cfg.stderr})
			if err != nil {
				return err
			}
			return instill.AddSkillRepo(cmd.Context(), libraryPath, args[0], cfg.runner, options)
		},
	}
	command.Flags().StringVar(&options.Name, "name", "", "namespace prefix for discovered skills (default: repository name)")
	command.Flags().StringVar(&options.Ref, "ref", "", "branch, tag, or 40-character commit SHA to pin (default: repository HEAD)")
	command.Flags().StringVar(&options.Root, "root", "", "subtree to scan (default: skills/ when present, else the repository root)")
	command.Flags().StringSliceVar(&options.Exclude, "exclude", nil, "repo-relative glob to exclude from discovery (repeatable)")
	return command
}

func newLibraryUpdatePluginMarketplaceCommand(cfg commandConfig) *cobra.Command {
	var ref string
	var dryRun, yes, acceptMove bool
	command := &cobra.Command{
		Use:   "plugin-marketplace <name>",
		Short: "Download the latest commit of a library plugin marketplace",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			libraryPath, err := instill.ResolveLibraryPath(instill.ConfigResolverOptions{Stdin: cfg.stdin, Stderr: cfg.stderr})
			if err != nil {
				return err
			}
			options := instill.UpdateOptions{Ref: ref, DryRun: dryRun, Yes: yes, AcceptMove: acceptMove}
			confirm, err := updateConfirm(cfg, options)
			if err != nil {
				return err
			}
			return instill.UpdatePluginMarketplaceWithOptions(cmd.Context(), libraryPath, args[0], cfg.runner, options, confirm, cfg.stdout)
		},
	}
	command.Flags().StringVar(&ref, "ref", "", "branch, tag, or 40-character commit SHA to resolve instead of the default branch")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "show the diff-review summary without changing the catalog")
	command.Flags().BoolVar(&yes, "yes", false, "accept pin changes without prompting")
	command.Flags().BoolVar(&acceptMove, "accept-move", false, "accept a package subpath move")
	return command
}

func newLibraryUpdateSkillRepoCommand(cfg commandConfig) *cobra.Command {
	var ref string
	var dryRun, yes, acceptMove bool
	command := &cobra.Command{
		Use:   "skill-repo <name>",
		Short: "Refresh every skill from a library skill repository",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			libraryPath, err := instill.ResolveLibraryPath(instill.ConfigResolverOptions{Stdin: cfg.stdin, Stderr: cfg.stderr})
			if err != nil {
				return err
			}
			options := instill.UpdateOptions{Ref: ref, DryRun: dryRun, Yes: yes, AcceptMove: acceptMove}
			confirm, err := updateConfirm(cfg, options)
			if err != nil {
				return err
			}
			return instill.UpdateSkillRepo(cmd.Context(), libraryPath, args[0], cfg.runner, options, confirm)
		},
	}
	command.Flags().StringVar(&ref, "ref", "", "branch, tag, or 40-character commit SHA to resolve instead of the default branch")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "show the diff-review summary without changing the catalog")
	command.Flags().BoolVar(&yes, "yes", false, "accept pin changes without prompting")
	command.Flags().BoolVar(&acceptMove, "accept-move", false, "accept a package subpath move")
	return command
}

func newLibraryShowCommand(cfg commandConfig) *cobra.Command {
	var typ instill.LibraryType
	var filter string

	command := &cobra.Command{
		Use:   "show",
		Short: "Show typed catalog entries from the configured library",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			libraryPath, err := instill.ResolveLibraryPath(instill.ConfigResolverOptions{
				Stdin:  cfg.stdin,
				Stderr: cfg.stderr,
			})
			if err != nil {
				return err
			}

			return instill.ShowCatalog(libraryPath, typ, filter, cfg.stdout)
		},
	}

	command.Flags().Var(newLibraryTypeValue(&typ), "type", "catalog type: skill, plugin, mcp, or instruction")
	command.Flags().StringVar(&filter, "filter", "", "case-insensitive name substring")
	_ = command.MarkFlagRequired("type")

	return command
}

type libraryTypeValue struct {
	target *instill.LibraryType
}

func newLibraryTypeValue(target *instill.LibraryType) *libraryTypeValue {
	return &libraryTypeValue{target: target}
}

func (value *libraryTypeValue) String() string {
	if value == nil || value.target == nil {
		return ""
	}
	return string(*value.target)
}

func (value *libraryTypeValue) Set(raw string) error {
	typ := instill.LibraryType(raw)
	if err := instill.ValidateLibraryType(typ); err != nil {
		return err
	}
	*value.target = typ
	return nil
}

func (value *libraryTypeValue) Type() string {
	return "library-type"
}
