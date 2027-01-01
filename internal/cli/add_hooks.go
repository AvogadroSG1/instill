package cli

import (
	"github.com/AvogadroSG1/instill/internal/instill"
	"github.com/spf13/cobra"
)

func newAddHooksCommand(cfg commandConfig) *cobra.Command {
	return &cobra.Command{
		Use:   "add-hooks",
		Short: "Add the instill-sync session_start extension for pi/omp targets",
		Long: `Add the instill-sync session_start extension for pi/omp targets.

When run in an interactive terminal (TTY), writes
.pi/extensions/instill-sync.ts and/or .omp/extensions/instill-sync.ts,
tracked in .instill-extensions.json, and never touches
.claude/settings.json.

When stdin is not a TTY, exits 0 silently as a no-op.`,
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			isTTY := cfg.isTTY
			if isTTY == nil {
				isTTY = instill.IsTerminal
			}
			if !isTTY(cfg.stdin) {
				return nil
			}

			cwd := cfg.cwd
			if cwd == "" {
				cwd = "."
			}
			project, found, err := instill.FindProject(cwd)
			if err != nil {
				return err
			}
			if !found {
				return instill.NewExitError(instill.ExitGeneral, "error: no manifest found — run 'instill init' first")
			}
			if _, err := instill.ReadAPMManifest(project.ManifestPath); err != nil {
				return err
			}

			return instill.AddHooksWithOptions(instill.AddHooksOptions{Project: project, Stdin: cfg.stdin, Stdout: cfg.stdout, Stderr: cfg.stderr, IsTTY: cfg.isTTY})
		},
	}
}
