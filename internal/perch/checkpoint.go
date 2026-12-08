package perch

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// checkpoints is the Checkpoint record of one Run (ADR-0005): the Perch
// commits on the first-parent history of ref in dir, back to the Run's start
// Checkpoint.
type checkpoints struct{ dir, ref string }

// worktreeCheckpoints is the record at the worktree's HEAD; only it can mark.
func worktreeCheckpoints(worktree string) checkpoints {
	return checkpoints{dir: worktree, ref: "HEAD"}
}

func branchCheckpoints(project, slug string) checkpoints {
	return checkpoints{dir: project, ref: "perch/" + slug}
}

// scratch is the path, relative to the worktree, of a Run file under
// .scratch/<slug>/.
func (c checkpoints) scratch(name string) string {
	slug, ok := strings.CutPrefix(c.ref, "perch/")
	if !ok {
		slug = filepath.Base(c.dir)
	}
	return filepath.Join(".scratch", slug, name)
}

// history is what the record says about a Run.
type history struct {
	// Start is the start Checkpoint, Base its parent, BaseBranch its
	// Perch-Base trailer and Description its decoded Perch-Description.
	Start, Base, BaseBranch, Description string
	// Last is the newest Perch commit, a Checkpoint or a Perch-Kept commit:
	// where resume resets to.
	Last string
	// Foreign are the first-parent commits after Last that Perch didn't make,
	// newest first.
	Foreign []string
	stages  map[string]string
}

func (h history) done(stage string) bool {
	_, ok := h.stages[stage]
	return ok
}

// commit is the newest Checkpoint of stage, or "".
func (h history) commit(stage string) string { return h.stages[stage] }

// read follows first parents only, back to the nearest start Checkpoint,
// because a Run or branch merged into this one carries Checkpoints of its own.
func (c checkpoints) read(ctx context.Context) (history, error) {
	out, err := gitStdout(ctx, c.dir, "log", "--first-parent", "--format=%H%x1f%P%x1f"+
		"%(trailers:key=Perch-Checkpoint,valueonly,separator=%x2C)%x1f%(trailers:key=Perch-Kept,valueonly,separator=%x2C)%x1f"+
		"%(trailers:key=Perch-Base,valueonly,separator=%x2C)%x1f%(trailers:key=Perch-Description,valueonly,separator=%x2C)%x1e", c.ref, "--")
	if err != nil {
		return history{}, err
	}
	h := history{stages: map[string]string{}}
	for _, record := range strings.Split(out, "\x1e") {
		fields := strings.Split(strings.TrimSpace(record), "\x1f")
		if len(fields) != 6 {
			continue
		}
		hash, stage, kept := fields[0], strings.TrimSpace(fields[2]), strings.TrimSpace(fields[3])
		if stage == "" && kept == "" {
			if h.Last == "" {
				h.Foreign = append(h.Foreign, hash)
			}
			continue
		}
		if h.Last == "" {
			h.Last = hash
		}
		if stage == "" {
			continue
		}
		if _, ok := h.stages[stage]; !ok {
			h.stages[stage] = hash
		}
		if stage == "start" {
			h.Start, h.BaseBranch = hash, strings.TrimSpace(fields[4])
			if parents := strings.Fields(fields[1]); len(parents) > 0 {
				h.Base = parents[0]
			}
			if err := json.Unmarshal([]byte(strings.TrimSpace(fields[5])), &h.Description); err != nil {
				return history{}, fmt.Errorf("read the Run identity of %s: %w", c.ref, err)
			}
			return h, nil
		}
	}
	return history{}, fmt.Errorf("no start Checkpoint on the first-parent history of %s", c.ref)
}

// artefact is a file, relative to the worktree, that a Checkpoint must hold
// even when the Project ignores it, as .scratch often is.
type artefact struct {
	name  string
	shown *string
}

// approved is an artefact the developer approved, which must still equal
// what they were shown.
func approved(name, shown string) artefact { return artefact{name: name, shown: &shown} }

// written is a model-written artefact the developer was not shown, such as
// review findings.
func written(name string) artefact { return artefact{name: name} }

// maxArtefactBytes is the largest artefact any Stage writes: the Spec.
const maxArtefactBytes = maxSpecBytes

// verify fails unless every approved artefact is unchanged since it was
// shown and the worktree changed nothing but the artefacts.
func (c checkpoints) verify(ctx context.Context, stage string, with ...artefact) error {
	allowed := map[string]bool{}
	for _, a := range with {
		allowed[filepath.ToSlash(a.name)] = true
		if a.shown == nil {
			continue
		}
		data, err := readWorktreeFile(c.dir, a.name, stage, "approved", maxArtefactBytes)
		if err != nil {
			return err
		}
		if string(data) != *a.shown {
			return fmt.Errorf("%s: %s changed after it was shown; refusing to checkpoint unreviewed content", stage, a.name)
		}
	}
	// Without --no-renames, a staged rename onto an artefact's path would
	// hide the source file's deletion behind the artefact's own name.
	changed, err := gitStdout(ctx, c.dir, "diff", "--no-ext-diff", "--name-only", "--no-renames", "-z", "HEAD")
	if err != nil {
		return err
	}
	untracked, err := gitStdout(ctx, c.dir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	var unreviewed []string
	for _, file := range strings.Split(changed+"\x00"+untracked, "\x00") {
		if file != "" && !allowed[file] {
			unreviewed = append(unreviewed, file)
		}
	}
	if len(unreviewed) > 0 {
		return fmt.Errorf("%s: refusing to checkpoint changes the developer did not review: %s", stage, strings.Join(unreviewed, ", "))
	}
	return nil
}

// mark commits the Checkpoint of stage. Without artefacts it commits the
// whole worktree; with them it first verifies them and commits only them.
// An unchanged worktree still gets its Checkpoint, as an empty commit.
func (c checkpoints) mark(ctx context.Context, stage string, with ...artefact) error {
	return c.commitCheckpoint(ctx, stage, with)
}

// start makes the Run's first Checkpoint, which carries its identity.
func (c checkpoints) start(ctx context.Context, redactedDescription, baseBranch string) error {
	description, err := json.Marshal(redactedDescription)
	if err != nil {
		return err
	}
	return c.commitCheckpoint(ctx, "start", nil, "Perch-Description: "+string(description), "Perch-Base: "+baseBranch)
}

// delivered makes the deliver Checkpoint, recording the pull request at url
// and holding its description pr.
func (c checkpoints) delivered(ctx context.Context, url string, pr artefact) error {
	return c.commitCheckpoint(ctx, "deliver", []artefact{pr}, "Perch-PR: "+url)
}

// keep commits the developer's changes as a Perch-Kept commit, which resume
// continues from but which marks no Stage done.
func (c checkpoints) keep(ctx context.Context) error {
	if _, err := gitCommand(ctx, c.dir, "add", "--all"); err != nil {
		return err
	}
	_, err := gitCommand(ctx, c.dir, "commit", "--allow-empty", "-m", "Perch: keep developer changes\n\nPerch-Kept: developer changes")
	return err
}

func (c checkpoints) commitCheckpoint(ctx context.Context, stage string, with []artefact, trailers ...string) error {
	if len(with) > 0 {
		if err := c.verify(ctx, stage, with...); err != nil {
			return err
		}
		add := []string{"add", "--force", "--"}
		for _, a := range with {
			add = append(add, a.name)
		}
		if _, err := gitCommand(ctx, c.dir, add...); err != nil {
			return err
		}
	}
	if _, err := gitCommand(ctx, c.dir, "add", "--all"); err != nil {
		return err
	}
	message := "Perch: " + stage + "\n\nPerch-Checkpoint: " + stage
	if len(trailers) > 0 {
		message += "\n" + strings.Join(trailers, "\n")
	}
	_, err := gitCommand(ctx, c.dir, "commit", "--allow-empty", "-m", message)
	return err
}
