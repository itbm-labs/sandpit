package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/gitsource"
	"github.com/itbm-labs/sandpit/internal/skills"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The skills of the user. The CLI reads the source, because a folder and the
// logins of Git are on the computer of the user, and sends the files to the
// daemon. The texts of a skill are untrusted, so each one goes through kitCell
// or kitLine.

func (a *app) skillCmd() *cobra.Command {
	cmd := groupCmd("skill", "Add skills for the agents")
	cmd.Aliases = []string{"skills"}
	cmd.Long = `Skill manages the skills that Sandpit gives to the agents in the sandboxes. A
skill is a folder with the file SKILL.md: instructions for the agent, and the
files that they use. Sandpit keeps a copy of each skill, and each sandbox gets
the copy at its next start, read-only, in the skills folder of its agent.

An agent follows the text of a skill and can run its scripts. Add only the
skills of authors that you trust.`
	cmd.AddCommand(a.skillAddCmd(), a.skillLsCmd(), a.skillUpdateCmd(), a.skillRmCmd())
	return cmd
}

// fetchGit gets a commit of a Git repository. Tests change it.
var fetchGit = gitsource.Fetch

// skillSource is a source that the CLI read: a folder, and the fields for the
// daemon.
type skillSource struct {
	dir string
	// git is the parsed Git source, or nil for a folder.
	git    *gitsource.Source
	source string
	commit string
	// clean removes the temporary files.
	clean func()
}

// openSkillSource gets the folder of a source. For a Git source, it gets the
// commit into a temporary folder.
func (a *app) openSkillSource(ctx context.Context, src string, git *gitsource.Source) (*skillSource, error) {
	if git == nil {
		p, err := a.hostPath(src)
		if err != nil {
			return nil, err
		}
		if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
			return nil, &cmdError{msg: fmt.Sprintf("the folder %s does not exist", kitLine(p)),
				hint: "Give the folder of a skill, or a Git URL such as https://github.com/acme/skills"}
		}
		return &skillSource{dir: p, source: p, clean: func() {}}, nil
	}
	tmp, err := os.MkdirTemp("", "sandpit-skill-")
	if err != nil {
		return nil, err
	}
	clean := func() { _ = os.RemoveAll(tmp) }
	a.infof("Get %s", kitLine(git.String()))
	commit, folder, err := fetchGit(ctx, *git, filepath.Join(tmp, "repo"))
	if err != nil {
		clean()
		return nil, &cmdError{msg: kitLine(err.Error()), hint: "Check the URL and the ref with: git ls-remote " + kitLine(git.URL)}
	}
	return &skillSource{dir: folder, git: git, source: git.URL, commit: commit, clean: clean}, nil
}

// skillPack is one skill that the CLI read.
type skillPack struct {
	skill skills.Skill
	tar   []byte
	notes []string
}

// pack reads the skill in the folder rel of the source.
func (s *skillSource) pack(rel string, sk skills.Skill) (*skillPack, error) {
	sk.Source, sk.Commit = s.source, s.commit
	dir := s.dir
	switch {
	case s.git != nil:
		sk.Ref = s.git.Ref
		if sk.Path = path.Join(s.git.Path, rel); sk.Path == "." {
			sk.Path = ""
		}
	case rel != ".":
		sk.Source = filepath.Join(s.source, filepath.FromSlash(rel))
	}
	if rel != "." {
		dir = filepath.Join(s.dir, filepath.FromSlash(rel))
	}
	var b bytes.Buffer
	notes, err := skills.Pack(dir, &b)
	if err != nil {
		return nil, err
	}
	got, err := skills.Inspect(sk, bytes.NewReader(b.Bytes()))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", skillAt(sk), err)
	}
	return &skillPack{skill: got, tar: b.Bytes(), notes: notes}, nil
}

// skillAt names the place of a skill.
func skillAt(sk skills.Skill) string {
	if sk.Path != "" {
		return sk.Path + " of " + sk.Source
	}
	return sk.Source
}

// params are the parameters of the request for p.
func (p *skillPack) params(replace bool) api.AddSkillParams {
	sk := p.skill
	scope := api.SkillScope(sk.Scope)
	return api.AddSkillParams{Source: sk.Source, Name: textPtr(sk.Name), Commit: textPtr(sk.Commit), Ref: textPtr(sk.Ref), Path: textPtr(sk.Path),
		Scope: &scope, Workspace: textPtr(sk.Workspace), Agents: textPtr(strings.Join(sk.Agents, ",")), Replace: &replace}
}

// send sends the skill to the daemon.
func (p *skillPack) send(ctx context.Context, c *client.Client, replace bool) (*api.Skill, error) {
	got, err := c.AddSkill(ctx, p.params(replace), bytes.NewReader(p.tar))
	if client.IsUnknownCall(err) {
		return nil, &cmdError{msg: "this daemon does not keep skills", hint: "Update Sandpit on the host of the daemon."}
	}
	return got, err
}

// print shows the skill: the source and the licence before all.
func (p *skillPack) print(w io.Writer) {
	sk := p.skill
	fmt.Fprintf(w, "Skill:        %s\n", kitLine(sk.Name))
	if sk.Description != "" {
		fmt.Fprintf(w, "Description:  %s\n", kitLine(sk.Description))
	}
	fmt.Fprintf(w, "Source:       %s\n", kitLine(skillAt(sk)))
	if sk.Commit != "" {
		fmt.Fprintf(w, "Commit:       %s\n", kitLine(sk.Commit))
	}
	fmt.Fprintf(w, "License:      %s\n", skillLicense(sk.License))
	fmt.Fprintf(w, "Files:        %d (%s)\n", sk.Files, skillSize(sk.Bytes))
	for i, n := range p.notes {
		if i == 5 {
			fmt.Fprintf(w, "Note:         %d more files stay out\n", len(p.notes)-i)
			break
		}
		fmt.Fprintf(w, "Note:         %s\n", kitLine(n))
	}
}

func skillLicense(l string) string {
	if l == "" {
		return "none given"
	}
	return kitCell(l)
}

func skillSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// skillScopeFlags are --project and --workspace.
type skillScopeFlags struct {
	project   bool
	workspace string
}

func (f *skillScopeFlags) add(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.project, "project", false, "only for the sandboxes of a project folder: the current folder, or --workspace")
	cmd.Flags().StringVar(&f.workspace, "workspace", "", "project folder of the skill (implies --project; on a remote host, a folder of the server)")
}

// scope returns the scope and the workspace.
func (f *skillScopeFlags) scope(a *app, cmd *cobra.Command) (scope, workspace string, err error) {
	switch {
	case f.workspace == "" && !f.project:
		return skills.ScopeUser, "", nil
	case a.remote() && f.workspace == "":
		return "", "", usagef(cmd, "--project needs --workspace: on a remote host, give the project folder on the server")
	case a.remote():
		workspace, err = serverPath(cmd, "--workspace", f.workspace)
	case f.workspace == "":
		workspace, err = a.hostPath(".")
	default:
		workspace, err = a.hostPath(f.workspace)
	}
	return skills.ScopeProject, workspace, err
}

func (a *app) skillAddCmd() *cobra.Command {
	var scope skillScopeFlags
	var ref, dir, name string
	var agentList []string
	var all, replace, dry bool
	cmd := &cobra.Command{
		Use:   "add SOURCE [--path DIR] [--ref REF] [--project] [--agent AGENT]...",
		Short: "Add a skill from a folder or a Git repository",
		Long: `Add copies a skill to Sandpit and shows its source and its license. SOURCE is a
folder on this computer, or the URL of a Git repository (https:// or ssh://).
For a Git repository, Sandpit keeps the full commit. The skill stays at this
commit until you run sandpit skill update.

When the source has more than one skill, name one with --path, or add them all
with --all. Each sandbox gets the skill at its next start. With --project, only
the sandboxes of the project folder get it. With --agent, only the sandboxes of
that agent get it.

A kit can also bring a skill: give the kit to the sandbox with --kit.`,
		Example: `  sandpit skill add ./skills/release-notes
  sandpit skill add https://github.com/acme/skills --path skills/pdf --ref v1.2
  sandpit skill add https://github.com/acme/skills --all --project`,
		Args: exactArgs(1, "one source"),
		RunE: func(cmd *cobra.Command, args []string) error {
			sk := skills.Skill{Name: name, Agents: agentList}
			var err error
			if sk.Scope, sk.Workspace, err = scope.scope(a, cmd); err != nil {
				return err
			}
			if all && (name != "" || dir != "") {
				return usagef(cmd, "--all does not work with --name or --path")
			}
			var git *gitsource.Source
			src := args[0]
			if gitsource.Is(src) {
				g, err := gitsource.Parse(src)
				if err != nil {
					return usagef(cmd, "%s: %s", kitLine(src), err)
				}
				if ref != "" {
					g.Ref = ref
				}
				if err := gitsource.CheckRef(g.Ref); err != nil {
					return usagef(cmd, "--ref: %s", err)
				}
				git = &g
			} else if ref != "" {
				return usagef(cmd, "--ref needs a Git URL as the source")
			}
			s, err := a.openSkillSource(cmd.Context(), src, git)
			if err != nil {
				return err
			}
			defer s.clean()
			list, err := findSkills(s, dir, all)
			if err != nil {
				return err
			}
			var c *client.Client
			if !dry {
				if c, err = a.client(); err != nil {
					return err
				}
			}
			w := a.out
			if a.jsonOut() || a.quiet {
				w = a.errOut
			}
			added := []api.Skill{}
			for i, rel := range list {
				p, err := s.pack(rel, sk)
				if err != nil {
					return skillSourceError(err)
				}
				if i > 0 {
					fmt.Fprintln(w)
				}
				p.print(w)
				if dry {
					continue
				}
				got, err := p.send(cmd.Context(), c, replace)
				if err != nil {
					return err
				}
				added = append(added, *got)
			}
			switch {
			case a.jsonOut():
				return a.printJSON(added)
			case dry:
				a.infof("Sandpit added nothing (--dry-run).")
			case a.quiet:
				for _, sk := range added {
					fmt.Fprintln(a.out, kitCell(sk.Name))
				}
			default:
				a.infof("Each sandbox of the scope gets the skill at its next start.")
			}
			return nil
		},
	}
	scope.add(cmd)
	fl := cmd.Flags()
	fl.StringVar(&dir, "path", "", "folder of the skill in the source")
	fl.StringVar(&ref, "ref", "", "branch, tag or full commit of a Git source (default: the default branch)")
	fl.StringVar(&name, "name", "", "name of the skill (default: the name in SKILL.md)")
	fl.StringArrayVar(&agentList, "agent", nil, "agent that gets the skill (repeatable; default: all agents)")
	fl.BoolVar(&all, "all", false, "add each skill of the source")
	fl.BoolVar(&replace, "replace", false, "replace a skill with the same name in the same scope")
	fl.BoolVar(&dry, "dry-run", false, "show the skill, its source and its license, and add nothing")
	return cmd
}

// findSkills returns the folders of the skills that the user wants, relative
// to the source.
func findSkills(s *skillSource, dir string, all bool) ([]string, error) {
	if dir != "" {
		rel := path.Clean(strings.Trim(filepath.ToSlash(dir), "/"))
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			return nil, &cmdError{msg: "--path must be a folder in the source"}
		}
		root, err := os.OpenRoot(s.dir)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		// A link of a repository must not lead out of it.
		fi, err := root.Stat(filepath.FromSlash(rel))
		if err != nil || !fi.IsDir() {
			return nil, &cmdError{msg: fmt.Sprintf("the source has no folder %s", kitLine(rel)), hint: "Show the skills of the source: leave out --path."}
		}
		return []string{rel}, nil
	}
	list, err := skills.Find(s.dir)
	switch {
	case err != nil:
		return nil, err
	case len(list) == 0:
		return nil, &cmdError{msg: "the source has no skill: no folder in it has the file " + skills.Manifest, hint: "Give the folder of a skill."}
	case len(list) == 1 || all:
		return list, nil
	}
	names := make([]string, 0, len(list))
	for i, l := range list {
		if i == 20 {
			names = append(names, fmt.Sprintf("and %d more", len(list)-i))
			break
		}
		names = append(names, l)
	}
	return nil, &cmdError{msg: fmt.Sprintf("the source has %d skills: %s", len(list), kitLine(strings.Join(names, ", "))),
		hint: "Name one with --path " + kitLine(list[0]) + ", or add them all with --all."}
}

// skillSourceError adds the hint for a skill with no usable name.
func skillSourceError(err error) error {
	if errors.Is(err, skills.ErrInvalid) {
		return &cmdError{msg: kitLine(err.Error()), hint: "Correct the skill. When only its name is not valid, give another one with --name."}
	}
	return err
}

func (a *app) skillLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the skills",
		Long: `Ls lists the skills that Sandpit keeps, with the source, the commit and the
license of each one. The scope user gives a skill to each sandbox. A path in the
column SCOPE is the project folder of the skill.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.ListSkills(cmd.Context())
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				if list == nil {
					list = []api.Skill{}
				}
				return a.printJSON(list)
			case a.quiet:
				for _, sk := range list {
					fmt.Fprintln(a.out, kitCell(sk.Name))
				}
				return nil
			}
			t := newTable(a.out, "NAME", "SCOPE", "AGENTS", "LICENSE", "COMMIT", "UPDATED", "SOURCE")
			for _, sk := range list {
				scope, agents, commit := string(sk.Scope), "all", str(sk.Commit)
				if sk.Workspace != nil {
					scope = *sk.Workspace
				}
				if l := deref(sk.Agents); len(l) > 0 {
					agents = strings.Join(l, ", ")
				}
				if commit = commit[:min(len(commit), 12)]; commit == "" {
					commit = "-"
				}
				t.row(kitCell(sk.Name), kitCell(scope), kitCell(agents), skillLicense(str(sk.License)), kitCell(commit), ago(sk.UpdatedAt),
					kitCell(skillAt(skills.Skill{Source: sk.Source, Path: str(sk.Path)})))
			}
			return t.flush()
		},
	}
}

// pickSkills returns the skills of the list with the names, or all skills. Of
// two skills with the same name, the flags select one.
func pickSkills(list []api.Skill, names []string, scope, workspace string, given bool) ([]api.Skill, error) {
	var out []api.Skill
	for _, sk := range list {
		if (len(names) == 0 || slices.Contains(names, sk.Name)) && (!given || string(sk.Scope) == scope && str(sk.Workspace) == workspace) {
			out = append(out, sk)
		}
	}
	for _, n := range names {
		if !slices.ContainsFunc(out, func(sk api.Skill) bool { return sk.Name == n }) {
			return nil, &cmdError{msg: fmt.Sprintf("no skill has the name %s in this scope", kitLine(n)), hint: "Show the skills: sandpit skill ls"}
		}
	}
	return out, nil
}

func (a *app) skillUpdateCmd() *cobra.Command {
	var scope skillScopeFlags
	var dry bool
	cmd := &cobra.Command{
		Use:   "update [NAME...]",
		Short: "Get the present version of skills from their sources",
		Long: `Update reads the sources of the skills again. For a Git source with a branch or
a tag, it gets the present commit, and shows the old and the new one. A skill
with a full commit as its ref does not change. With no NAME, update does all
skills. A folder source must be on this computer.`,
		Example: `  sandpit skill update
  sandpit skill update pdf --dry-run`,
		ValidArgsFunction: a.completeSkills,
		Args:              cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			sc, ws, err := scope.scope(a, cmd)
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.ListSkills(cmd.Context())
			if err != nil {
				return err
			}
			if list, err = pickSkills(list, args, sc, ws, sc == skills.ScopeProject); err != nil {
				return err
			}
			failed := 0
			updated := []api.Skill{}
			for _, sk := range list {
				got, msg, err := a.updateSkill(cmd.Context(), c, sk, dry)
				if err != nil {
					failed++
					a.warnf("%s: %s", kitCell(sk.Name), kitLine(err.Error()))
					continue
				}
				if got != nil {
					updated = append(updated, *got)
				}
				a.infof("%s: %s", kitCell(sk.Name), kitLine(msg))
			}
			if a.jsonOut() {
				if err := a.printJSON(updated); err != nil {
					return err
				}
			}
			if failed > 0 {
				return &cmdError{msg: fmt.Sprintf("%d of %d skills did not update", failed, len(list)), hint: "The skills that did not update stay as they were."}
			}
			return nil
		},
	}
	scope.add(cmd)
	cmd.Flags().BoolVar(&dry, "dry-run", false, "show what changes, and change nothing")
	return cmd
}

// updateSkill reads the source of one skill again. It returns the new skill
// when it changed, and a text for the user.
func (a *app) updateSkill(ctx context.Context, c *client.Client, old api.Skill, dry bool) (*api.Skill, string, error) {
	var git *gitsource.Source
	if old.Commit != nil {
		if str(old.Ref) == *old.Commit {
			return nil, "stays at the commit " + short(*old.Commit), nil
		}
		g, err := gitsource.Parse(old.Source)
		if err != nil {
			return nil, "", err
		}
		g.Ref, g.Path = str(old.Ref), str(old.Path)
		git = &g
	}
	s, err := a.openSkillSource(ctx, old.Source, git)
	if err != nil {
		return nil, "", err
	}
	defer s.clean()
	p, err := s.pack(".", skills.Skill{Name: old.Name, Scope: string(old.Scope), Workspace: str(old.Workspace), Agents: deref(old.Agents)})
	if err != nil {
		return nil, "", err
	}
	change := "the files changed"
	if s.commit != "" {
		change = short(str(old.Commit)) + " -> " + short(s.commit)
	}
	if p.skill.Digest == old.Digest {
		return nil, "no change", nil
	}
	if l := p.skill.License; l != str(old.License) {
		change += "; the license is now: " + skillLicense(l)
	}
	if dry {
		return nil, "would change: " + change, nil
	}
	got, err := p.send(ctx, c, true)
	return got, change, err
}

// short returns the first part of a commit.
func short(commit string) string { return commit[:min(len(commit), 12)] }

func (a *app) skillRmCmd() *cobra.Command {
	var scope skillScopeFlags
	cmd := &cobra.Command{
		Use:     "rm NAME...",
		Aliases: []string{"remove"},
		Short:   "Remove skills",
		Long: `Rm removes the copies of the skills that Sandpit keeps. A sandbox that runs keeps
the skill until its next start. The source of the skill does not change. For a
skill of a project, give --project in its folder, or --workspace.`,
		Example:           `  sandpit skill rm pdf`,
		ValidArgsFunction: a.completeSkills,
		Args:              minArgs(1, "one or more skill names"),
		RunE: func(cmd *cobra.Command, args []string) error {
			sc, ws, err := scope.scope(a, cmd)
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			for _, n := range args {
				if err := c.DeleteSkill(cmd.Context(), n, api.SkillScope(sc), ws); err != nil {
					return err
				}
				if a.quiet {
					continue
				}
				fmt.Fprintln(a.out, kitCell(n))
			}
			return nil
		},
	}
	scope.add(cmd)
	return cmd
}
