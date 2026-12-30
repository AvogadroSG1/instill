package cli

import (
	"path/filepath"

	"github.com/AvogadroSG1/instill/internal/instill"
	"github.com/spf13/cobra"
)

func newPickSkillsCommand(cfg commandConfig) *cobra.Command {
	var libraryType string
	var removeMode bool
	var overwriteMode bool
	var depTargets []string
	var targetsCSV string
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
		depTargetsChanged := cmd.Flags().Changed("dep-targets")
		if depTargetsChanged {
			if typ != instill.LibraryTypePlugin || len(args) == 0 || removeMode || overwriteMode {
				return instill.NewExitError(instill.ExitGeneral, "error: --dep-targets requires a named plugin add (use --type plugin)")
			}
		}
		if overwriteMode && len(args) > 0 {
			return instill.NewExitError(instill.ExitGeneral, "error: --overwrite requires the complete interactive picker; omit entry names")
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
				Targets:     parseCSV(targetsCSV),
				TargetsSet:  targetsFlagProvided,
				Stdin:       cfg.stdin,
				Stdout:      cfg.stdout,
				Stderr:      cfg.stderr,
				Runner:      cfg.runner,
			})
		}

		add := args
		remove := []string{}
		if removeMode {
			add = nil
			remove = args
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
			Type:              typ,
			DependencyTargets: dependencyTargets,
			Targets:           parseCSV(targetsCSV),
			TargetsSet:        targetsFlagProvided,
			Runner:            cfg.runner,
			Stdout:            cfg.stdout,
		})
	}

	command.Flags().StringVar(&libraryType, "type", string(instill.LibraryTypeSkill), "library type to modify")
	command.Flags().BoolVar(&removeMode, "remove", false, "remove the named entries")
	command.Flags().BoolVar(&overwriteMode, "overwrite", false, "Replace the complete project selection and reset project targets, including manual entries")
	command.Flags().StringSliceVar(&depTargets, "dep-targets", nil, "Restrict each named plugin to these APM targets (comma-separated or repeatable)")
	command.Flags().StringVar(&targetsCSV, "targets", "", "comma-separated targets for a newly created manifest (first pick only)")
	command.MarkFlagsMutuallyExclusive("remove", "overwrite")
	return command
}
