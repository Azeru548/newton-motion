package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"newton/internal/app"
	"newton/internal/domain"
)

func (a *appCLI) newTUICmd() *cobra.Command {
	return &cobra.Command{
		Use:   "tui",
		Short: "Open the terminal dashboard",
		Long: `Open a keyboard-driven terminal dashboard over the same application
services as the CLI. It has four screens: the reference library, storyboard
revisions, renders and doctor health. Detail commands show analysis stages,
scenes, the approval diff since the previous revision, and render output. The
approve and reject commands always print that diff and wait for explicit
confirmation.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()
			return serveTUI(cmd.Context(), cmd.InOrStdin(), a.stdout, service, a.projectRef(resolved))
		},
	}
}

func serveTUI(ctx context.Context, in io.Reader, out io.Writer, service *app.Service, projectRef string) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 16*1024), 1<<20)
	if err := writeTUIOverview(ctx, out, service, projectRef); err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		fmt.Fprint(out, "\n[1] References  [2] Storyboard  [3] Renders  [4] Doctor  [h] Help  [r] Refresh  [q] Quit\n> ")
		if !scanner.Scan() {
			break
		}
		line := strings.TrimSpace(scanner.Text())
		fields := strings.Fields(line)
		if len(fields) == 0 {
			if err := writeTUIOverview(ctx, out, service, projectRef); err != nil {
				return err
			}
			continue
		}
		cmd := strings.ToLower(fields[0])
		var err error
		switch cmd {
		case "q", "quit", "exit":
			return nil
		case "1", "refs", "references":
			err = writeTUIReferences(ctx, out, service, projectRef)
		case "2", "storyboard", "storyboards":
			err = writeTUIStoryboards(ctx, out, service, projectRef)
		case "3", "renders":
			err = writeTUIRenders(ctx, out, service, projectRef)
		case "4", "doctor":
			err = writeTUIDoctor(ctx, out, service)
		case "r", "refresh":
			err = writeTUIOverview(ctx, out, service, projectRef)
		case "h", "help", "?":
			writeTUIHelp(out)
		case "ref":
			err = showTUIReference(ctx, out, service, projectRef, fields[1:])
		case "sb":
			err = showTUIStoryboard(ctx, out, service, projectRef, fields[1:])
		case "render":
			err = showTUIRender(ctx, out, service, projectRef, fields[1:])
		case "approve":
			err = tuiDecision(ctx, scanner, out, service, projectRef, fields[1:], true)
		case "reject":
			err = tuiDecision(ctx, scanner, out, service, projectRef, fields[1:], false)
		default:
			fmt.Fprintf(out, "unknown choice %q (type h for help)\n", line)
		}
		if err != nil {
			fmt.Fprintf(out, "error: %v\n", err)
		}
	}
	return scanner.Err()
}

func writeTUIHelp(out io.Writer) {
	fmt.Fprintln(out, "Commands:")
	fmt.Fprintln(out, "  1 | refs              list references")
	fmt.Fprintln(out, "  ref <index|id>        show reference stages and scenes")
	fmt.Fprintln(out, "  2 | storyboard        list storyboard revisions")
	fmt.Fprintln(out, "  sb <revision>         show scenes, hash and change diff")
	fmt.Fprintln(out, "  3 | renders           list render records")
	fmt.Fprintln(out, "  render <index|id>     show render spec, output and manifest")
	fmt.Fprintln(out, "  4 | doctor            health checks")
	fmt.Fprintln(out, "  approve <rev> <actor> [notes]   confirm with visible diff")
	fmt.Fprintln(out, "  reject <rev> <actor> <reason>   confirm with visible diff")
	fmt.Fprintln(out, "  r                     refresh overview")
	fmt.Fprintln(out, "  q                     quit")
}

func writeTUIOverview(ctx context.Context, out io.Writer, service *app.Service, projectRef string) error {
	fmt.Fprintln(out, "Newton TUI")
	project, err := service.OpenProject(ctx, projectRef)
	if err != nil {
		fmt.Fprintf(out, "project: not open (%v)\n", err)
		return nil
	}
	fmt.Fprintf(out, "project: %s (%s)\n", project.Name, project.ID)
	refs, err := service.ListReferences(ctx, project.ID.String())
	if err != nil {
		fmt.Fprintf(out, "references: unavailable (%v)\n", err)
	} else {
		fmt.Fprintf(out, "references: %d\n", len(refs))
	}
	versions, err := service.StoryboardVersions(ctx, project.ID.String())
	if err != nil {
		fmt.Fprintf(out, "storyboards: unavailable (%v)\n", err)
	} else {
		fmt.Fprintf(out, "storyboards: %d revision(s)\n", len(versions))
		if len(versions) > 0 {
			latest := versions[0]
			fmt.Fprintf(out, "latest storyboard: rev %d  %s  %s  %s\n",
				latest.Revision, latest.Status, latest.ContentHash, clip(latest.ContentHash, 12))
		}
	}
	renders, err := service.ProductionList(ctx, project.ID.String(), 5)
	if err != nil {
		fmt.Fprintf(out, "renders: unavailable (%v)\n", err)
	} else {
		fmt.Fprintf(out, "renders: %d\n", len(renders))
	}
	return nil
}

func writeTUIReferences(ctx context.Context, out io.Writer, service *app.Service, projectRef string) error {
	project, err := service.OpenProject(ctx, projectRef)
	if err != nil {
		fmt.Fprintf(out, "references: %v\n", err)
		return nil
	}
	refs, err := service.ListReferences(ctx, project.ID.String())
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "References (%d)\n", len(refs))
	for i, ref := range refs {
		fmt.Fprintf(out, "  [%d] %s  %s  %dx%d  %dms  %s\n",
			i+1, ref.ID, ref.Status, ref.Media.Width, ref.Media.Height,
			int64(ref.Media.Duration), ref.SourceURI)
	}
	if len(refs) == 0 {
		fmt.Fprintln(out, "  none")
	}
	return nil
}

func showTUIReference(ctx context.Context, out io.Writer, service *app.Service, projectRef string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: ref <index|id>")
	}
	refs, err := service.ListReferences(ctx, projectRef)
	if err != nil {
		return err
	}
	id := args[0]
	if n, err := strconv.Atoi(id); err == nil && n >= 1 && n <= len(refs) {
		id = refs[n-1].ID.String()
	}
	detail, err := service.GetReference(ctx, id)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Reference %s (%s)\n", detail.Reference.ID, detail.Reference.Status)
	fmt.Fprintf(out, "  source: %s\n", detail.Reference.SourceURI)
	fmt.Fprintf(out, "  media: %dx%d %dms fps %d/%d\n", detail.Reference.Media.Width, detail.Reference.Media.Height,
		int64(detail.Reference.Media.Duration), detail.Reference.Media.Rate.Num, detail.Reference.Media.Rate.Den)
	fmt.Fprintf(out, "  rights: %s\n", detail.Reference.Rights.License)
	if detail.Transcript != nil && detail.Transcript.Text != "" {
		fmt.Fprintf(out, "  transcript: %s\n", clip(detail.Transcript.Text, 120))
	}
	if len(detail.Stages) > 0 {
		fmt.Fprintln(out, "  stages:")
		for _, st := range detail.Stages {
			fmt.Fprintf(out, "    %-10s %-9s %dms", st.Stage, st.State, st.DurationMS)
			if st.Detail != "" {
				fmt.Fprintf(out, "  %s", st.Detail)
			}
			fmt.Fprintln(out)
		}
	}
	fmt.Fprintf(out, "  scenes (%d):\n", len(detail.Scenes))
	for i, scene := range detail.Scenes {
		fmt.Fprintf(out, "    [%d] %d-%dms  %s  %s\n", i+1, scene.Range.Start, scene.Range.End,
			string(scene.Composition.ShotSize), string(scene.Motion.Category))
		if scene.Summary() != "" {
			fmt.Fprintf(out, "        %s\n", scene.Summary())
		}
	}
	return nil
}

func writeTUIStoryboards(ctx context.Context, out io.Writer, service *app.Service, projectRef string) error {
	project, err := service.OpenProject(ctx, projectRef)
	if err != nil {
		fmt.Fprintf(out, "storyboards: %v\n", err)
		return nil
	}
	versions, err := service.StoryboardVersions(ctx, project.ID.String())
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Storyboard revisions (%d)\n", len(versions))
	for i, sb := range versions {
		fmt.Fprintf(out, "  [%d] rev %d  %s  %s  %s  %d scene(s)  %dms\n",
			i+1, sb.Revision, sb.ID, sb.Status, clip(sb.ContentHash, 12), len(sb.Graph.Scenes), int64(sb.Graph.TotalDuration()))
	}
	if len(versions) == 0 {
		fmt.Fprintln(out, "  none")
	}
	return nil
}

func showTUIStoryboard(ctx context.Context, out io.Writer, service *app.Service, projectRef string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sb <revision>")
	}
	rev, err := strconv.Atoi(args[0])
	if err != nil {
		return fmt.Errorf("invalid revision %q", args[0])
	}
	versions, err := service.StoryboardVersions(ctx, projectRef)
	if err != nil {
		return err
	}
	var selected *domain.Storyboard
	for i := range versions {
		if versions[i].Revision == rev {
			selected = &versions[i]
			break
		}
	}
	if selected == nil {
		return fmt.Errorf("storyboard revision %d does not exist", rev)
	}
	writeStoryboardDetail(out, versions, selected)
	return nil
}

func writeStoryboardDetail(out io.Writer, versions []domain.Storyboard, sb *domain.Storyboard) {
	fmt.Fprintf(out, "Storyboard rev %d  %s  status=%s\n", sb.Revision, sb.ID, sb.Status)
	fmt.Fprintf(out, "  content_hash: %s\n", sb.ContentHash)
	fmt.Fprintf(out, "  brief_hash:   %s\n", sb.BriefHash)
	fmt.Fprintf(out, "  generator:    %s\n", sb.Generator)
	fmt.Fprintf(out, "  duration:     %dms in %d scene(s)\n", int64(sb.Graph.TotalDuration()), len(sb.Graph.Scenes))
	for i, scene := range sb.Graph.Scenes {
		fmt.Fprintf(out, "  [%d] %-10s %5dms  %s  (%d layer(s))\n",
			i+1, scene.Intent, scene.DurationMS, scene.Summary, len(scene.Layers))
	}
	writeApprovalDiff(out, versions, sb)
}

func writeApprovalDiff(out io.Writer, versions []domain.Storyboard, sb *domain.Storyboard) {
	var previous *domain.Storyboard
	for i := range versions {
		if versions[i].Revision < sb.Revision &&
			(previous == nil || versions[i].Revision > previous.Revision) {
			previous = &versions[i]
		}
	}
	fmt.Fprintln(out, "  approval diff:")
	if previous == nil {
		fmt.Fprintln(out, "    first revision: no previous revision to compare")
		return
	}
	fmt.Fprintf(out, "    previous rev %d hash %s\n", previous.Revision, previous.ContentHash)
	fmt.Fprintf(out, "    current  rev %d hash %s\n", sb.Revision, sb.ContentHash)
	if previous.ContentHash == sb.ContentHash && len(previous.Graph.Scenes) == len(sb.Graph.Scenes) {
		fmt.Fprintln(out, "    no scene graph changes")
		return
	}
	max := len(previous.Graph.Scenes)
	if len(sb.Graph.Scenes) > max {
		max = len(sb.Graph.Scenes)
	}
	for i := 0; i < max; i++ {
		switch {
		case i >= len(previous.Graph.Scenes):
			fmt.Fprintf(out, "    + scene %d: %s (%dms)\n", i+1, sb.Graph.Scenes[i].Summary, sb.Graph.Scenes[i].DurationMS)
		case i >= len(sb.Graph.Scenes):
			fmt.Fprintf(out, "    - scene %d: %s (%dms)\n", i+1, previous.Graph.Scenes[i].Summary, previous.Graph.Scenes[i].DurationMS)
		case !reflect.DeepEqual(previous.Graph.Scenes[i], sb.Graph.Scenes[i]):
			fmt.Fprintf(out, "    ~ scene %d: %s (%dms) -> %s (%dms)\n", i+1,
				previous.Graph.Scenes[i].Summary, previous.Graph.Scenes[i].DurationMS,
				sb.Graph.Scenes[i].Summary, sb.Graph.Scenes[i].DurationMS)
		}
	}
}

func tuiDecision(ctx context.Context, scanner *bufio.Scanner, out io.Writer, service *app.Service, projectRef string, args []string, approve bool) error {
	verb := "approve"
	if !approve {
		verb = "reject"
	}
	if len(args) < 2 {
		return fmt.Errorf("usage: %s <revision> <actor> [notes]", verb)
	}
	rev, err := strconv.Atoi(args[0])
	if err != nil || rev <= 0 {
		return fmt.Errorf("invalid revision %q", args[0])
	}
	actor := args[1]
	notes := strings.Join(args[2:], " ")
	if !approve && strings.TrimSpace(notes) == "" {
		return fmt.Errorf("reject needs a reason after the actor")
	}
	versions, err := service.StoryboardVersions(ctx, projectRef)
	if err != nil {
		return err
	}
	var selected *domain.Storyboard
	for i := range versions {
		if versions[i].Revision == rev {
			selected = &versions[i]
			break
		}
	}
	if selected == nil {
		return fmt.Errorf("storyboard revision %d does not exist", rev)
	}
	writeStoryboardDetail(out, versions, selected)
	fmt.Fprintf(out, "Confirm %s of rev %d hash %s as %s? [y/N]: ", verb, rev, clip(selected.ContentHash, 12), actor)
	if !scanner.Scan() {
		return fmt.Errorf("cancelled: no confirmation")
	}
	if answer := strings.ToLower(strings.TrimSpace(scanner.Text())); answer != "y" && answer != "yes" {
		fmt.Fprintln(out, "cancelled")
		return nil
	}
	req := app.ApprovalRequest{
		ProjectRef: projectRef, StoryboardID: selected.ID.String(), Revision: rev,
		Actor: actor, Notes: notes,
	}
	var result app.ApprovalResult
	if approve {
		result, err = service.ApproveStoryboard(ctx, req)
	} else {
		result, err = service.RejectStoryboard(ctx, req)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s recorded for rev %d by %s; status=%s\n", verb, result.Storyboard.Revision, result.Approval.Actor, result.Storyboard.Status)
	return nil
}

func writeTUIRenders(ctx context.Context, out io.Writer, service *app.Service, projectRef string) error {
	project, err := service.OpenProject(ctx, projectRef)
	if err != nil {
		fmt.Fprintf(out, "renders: %v\n", err)
		return nil
	}
	renders, err := service.ProductionList(ctx, project.ID.String(), 20)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Renders (%d)\n", len(renders))
	for i, r := range renders {
		fmt.Fprintf(out, "  [%d] %s  %s  %s  %dx%d %s\n", i+1, r.ID, r.State, r.Spec.Mode,
			r.Spec.Width, r.Spec.Height, r.Spec.Format)
	}
	if len(renders) == 0 {
		fmt.Fprintln(out, "  none")
	}
	return nil
}

func showTUIRender(ctx context.Context, out io.Writer, service *app.Service, projectRef string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: render <index|id>")
	}
	renders, err := service.ProductionList(ctx, projectRef, 200)
	if err != nil {
		return err
	}
	id := args[0]
	if n, err := strconv.Atoi(id); err == nil && n >= 1 && n <= len(renders) {
		id = renders[n-1].ID.String()
	}
	r, err := service.ProductionShow(ctx, projectRef, id)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Render %s  state=%s\n", r.ID, r.State)
	fmt.Fprintf(out, "  storyboard: %s  hash=%s\n", r.StoryboardID, r.ContentHash)
	fmt.Fprintf(out, "  spec: %s %dx%d %s/%s crf=%d preset=%s duration=%dms\n",
		r.Spec.Mode, r.Spec.Width, r.Spec.Height, r.Spec.Codec, r.Spec.Format,
		r.Spec.CRF, r.Spec.Preset, int64(r.Spec.DurationMS))
	if r.Output != nil {
		fmt.Fprintf(out, "  output: bytes=%d %dx%d %dms frames=%d %s/%s sha256=%s\n",
			r.Output.Bytes, r.Output.Width, r.Output.Height, int64(r.Output.DurationMS),
			r.Output.Frames, r.Output.Codec, r.Output.Format, clip(r.Output.SHA256, 16))
	}
	if r.Manifest != nil {
		fmt.Fprintf(out, "  manifest: assets=%d scenes=%d frame_hashes=%s\n",
			len(r.Manifest.Assets), len(r.Manifest.Scenes), clip(r.Manifest.FrameHashes, 16))
	}
	if r.Error != "" {
		fmt.Fprintf(out, "  error: %s\n", r.Error)
	}
	return nil
}

func writeTUIDoctor(ctx context.Context, out io.Writer, service *app.Service) error {
	report, err := service.Doctor(ctx, app.DoctorOptions{})
	if err != nil {
		fmt.Fprintf(out, "doctor: %v\n", err)
		return nil
	}
	fmt.Fprintln(out, "Doctor")
	for _, check := range report.Checks {
		fmt.Fprintf(out, "  %-16s %s", check.Name, check.Status)
		if check.Detail != "" {
			fmt.Fprintf(out, "  %s", check.Detail)
		}
		fmt.Fprintln(out)
		if check.Hint != "" {
			fmt.Fprintf(out, "    hint: %s\n", check.Hint)
		}
	}
	if report.OK() {
		fmt.Fprintln(out, "  healthy")
	} else {
		fmt.Fprintln(out, "  unhealthy")
	}
	return nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
