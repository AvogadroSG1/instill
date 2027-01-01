package cli

import (
	"path/filepath"
	"strings"

	"github.com/AvogadroSG1/instill/internal/instill"
	"github.com/spf13/cobra"
)

func newPickSkillsCommand(cfg commandConfig) *cobra.Command {
	var libraryType string
	var removeMode bool
	var overwriteMode bool
	var depTargets []string
	var targetsCSV string
	var noSync bool
	command := &cobra.Command{
		Use:   "pick [name...]",
		Short: "Add or remove library entries from the project manifest",
	}

	command.RunE = func(cmd *cobra.Command, args []string) error {
		typ := instill.LibraryType(libraryType)
		if typ == "" {
			typ = instill.LibraryTypeSkill
		}
		if err := instill.ValidateLibraryType(typ); err != nil {
			return err
		}
		typeFlagChanged := cmd.Flags().Changed("type")
		depTargetsChanged := cmd.Flags().Changed("dep-targets")
		entries, err := parseCanonicalPickRefs(args, typ, typeFlagChanged)
		if err != nil {
			return err
		}
		if depTargetsChanged {
			if overwriteMode || len(entries) == 0 {
				return instill.NewExitError(instill.ExitGeneral, "error: --dep-targets requires a named plugin add (use --type plugin)")
			}
			for _, entry := range entries {
				if entry.Type != instill.LibraryTypePlugin {
					return instill.NewExitError(instill.ExitGeneral, "error: --dep-targets requires a named plugin add (use --type plugin)")
				}
			}
			if removeMode {
				return instill.NewExitError(instill.ExitGeneral, "error: --dep-targets requires a named plugin add (use --type plugin)")
			}
		}
		if overwriteMode && len(args) > 0 {
			return instill.NewExitError(instill.ExitGeneral, "error: --overwrite requires the complete interactive picker; omit entry names")
		}
		if overwriteMode && noSync {
			return instill.NewExitError(instill.ExitGeneral, "error: --overwrite requires synchronization; --no-sync is not supported with --overwrite")
		}
		if overwriteMode {
			isTTY := cfg.isTTY
			if isTTY == nil {
				isTTY = instill.IsTerminal
			}
			if !isTTY(cfg.stdin) {
				return instill.NewExitError(instill.ExitGeneral, "error: --overwrite requires an interactive terminal; stdin is not a terminal")
			}
		}

		cwd := cfg.cwd
		if cwd == "" {
			cwd = "."
		}

		libraryPath, err := instill.ResolveLibraryPath(instill.ConfigResolverOptions{
			Stdin:  cfg.stdin,
			Stderr: cfg.stderr,
		})
		if err != nil {
			return err
		}

		project, found, err := instill.FindProject(cwd)
		if err != nil {
			return err
		}
		targetsFlagProvided := cmd.Flags().Changed("targets")
		if targetsFlagProvided && found {
			return instill.NewExitError(instill.ExitGeneral, "error: --targets is only accepted when creating a new manifest; use 'instill targets' to change targets on an existing project")
		}
		if !found {
			if removeMode {
				return instill.NewExitError(instill.ExitGeneral, "error: pick --remove requires an existing manifest; run 'instill init' first")
			}
			abs, absErr := filepath.Abs(cwd)
			if absErr != nil {
				return instill.NewExitError(instill.ExitGeneral, "error: cannot resolve project path: "+absErr.Error())
			}
			project = instill.Project{
				Root:             abs,
				ManifestPath:     filepath.Join(abs, "apm.yml"),
				SymlinkDir:       filepath.Join(abs, ".claude", "skills"),
				AgentsSymlinkDir: filepath.Join(abs, ".agents", "skills"),
			}
		}

		if len(args) == 0 && !removeMode {
			runPicker := cfg.pickTUI
			if runPicker == nil {
				runPicker = instill.RunPickTUI
			}
			return runPicker(instill.PickTUIOptions{
				Project:     project,
				LibraryPath: libraryPath,
				InitialType: typ,
				Overwrite:   overwriteMode,
				NoSync:      noSync,
				Targets:     parseCSV(targetsCSV),
				TargetsSet:  targetsFlagProvided,
				Stdin:       cfg.stdin,
				Stdout:      cfg.stdout,
				Stderr:      cfg.stderr,
				IsTTY:       cfg.isTTY,
				Runner:      cfg.runner,
			})
		}

		add := args
		remove := []string{}
		if removeMode {
			add = nil
			remove = args
			for i := range entries {
				entries[i].Remove = true
			}
		}
		var dependencyTargets []string
		if depTargetsChanged {
			if depTargets == nil {
				dependencyTargets = []string{}
			} else {
				dependencyTargets = depTargets
			}
		}
		return instill.Pick(instill.PickOptions{
			Project:           project,
			LibraryPath:       libraryPath,
			Add:               add,
			Remove:            remove,
			Entries:           entries,
			Type:              typ,
			DependencyTargets: dependencyTargets,
			Targets:           parseCSV(targetsCSV),
			TargetsSet:        targetsFlagProvided,
			Runner:            cfg.runner,
			Stdout:            cfg.stdout,
			NoSync:            noSync,
			Stdin:             cfg.stdin,
			Stderr:            cfg.stderr,
			IsTTY:             cfg.isTTY,
		})
	}

	command.Flags().StringVar(&libraryType, "type", string(instill.LibraryTypeSkill), "library type to modify")
	command.Flags().BoolVar(&removeMode, "remove", false, "remove the named entries")
	command.Flags().BoolVar(&overwriteMode, "overwrite", false, "Replace the complete project selection and reset project targets, including manual entries")
	command.Flags().StringSliceVar(&depTargets, "dep-targets", nil, "Restrict each named plugin to these APM targets (comma-separated or repeatable)")
	command.Flags().StringVar(&targetsCSV, "targets", "", "comma-separated targets for a newly created manifest (first pick only)")
	command.Flags().BoolVar(&noSync, "no-sync", false, "write apm.yml and .apm/instructions/ without running apm install or prune")
	command.MarkFlagsMutuallyExclusive("remove", "overwrite")
	return command
}

// parseCanonicalPickRefs parses <type>:<name> args. Bare names inherit typ.
// A <type>: prefix conflicting with an explicitly passed --type is rejected.
func parseCanonicalPickRefs(args []string, typ instill.LibraryType, typeFlagChanged bool) ([]instill.PickEntry, error) {
	entries := make([]instill.PickEntry, 0, len(args))
	for _, arg := range args {
		if arg == "" {
			return nil, instill.NewExitError(instill.ExitGeneral, "error: empty entry name")
		}
		if idx := strings.Index(arg, ":"); idx >= 0 {
			prefix := instill.LibraryType(arg[:idx])
			name := arg[idx+1:]
			if name == "" {
				return nil, instill.NewExitError(instill.ExitGeneral, "error: invalid entry "+arg+": missing name after type prefix")
			}
			if err := instill.ValidateLibraryType(prefix); err != nil {
				return nil, instill.NewExitError(instill.ExitGeneral, "error: invalid entry type in "+arg+": use skill:<name>, plugin:<name>, mcp:<name>, or instruction:<name>")
			}
			if typeFlagChanged && prefix != typ {
				return nil, instill.NewExitError(instill.ExitGeneral, "error: entry "+arg+" conflicts with --type "+string(typ)+"; omit --type to use canonical <type>:<name> entries")
			}
			entries = append(entries, instill.PickEntry{Type: prefix, Name: name})
			continue
		}
		entries = append(entries, instill.PickEntry{Type: typ, Name: arg})
	}
	return entries, nil
}
