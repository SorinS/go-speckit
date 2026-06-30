package console

import (
	"strings"
)

// StepTracker ports _console.StepTracker — a hierarchical step tracker rendered
// as a Rich Tree. The live auto-refresh callback is supported for interactive
// use; Render returns the static tree string.
type StepTracker struct {
	Title string
	steps []*step
	index map[string]*step
	// RefreshCB, when set, is invoked after each mutation (live rendering).
	RefreshCB func()
}

type step struct {
	key    string
	label  string
	status string // pending, running, done, error, skipped
	detail string
}

// NewStepTracker creates a tracker with the given title.
func NewStepTracker(title string) *StepTracker {
	return &StepTracker{Title: title, index: map[string]*step{}}
}

func (t *StepTracker) maybeRefresh() {
	if t.RefreshCB != nil {
		func() {
			defer func() { _ = recover() }()
			t.RefreshCB()
		}()
	}
}

// Add appends a pending step if key is not already present.
func (t *StepTracker) Add(key, label string) {
	if _, ok := t.index[key]; ok {
		return
	}
	s := &step{key: key, label: label, status: "pending"}
	t.steps = append(t.steps, s)
	t.index[key] = s
	t.maybeRefresh()
}

// Start marks a step running. Complete/Error/Skip set terminal statuses.
func (t *StepTracker) Start(key, detail string)    { t.update(key, "running", detail) }
func (t *StepTracker) Complete(key, detail string) { t.update(key, "done", detail) }
func (t *StepTracker) Error(key, detail string)    { t.update(key, "error", detail) }
func (t *StepTracker) Skip(key, detail string)     { t.update(key, "skipped", detail) }

func (t *StepTracker) update(key, status, detail string) {
	if s, ok := t.index[key]; ok {
		s.status = status
		if detail != "" {
			s.detail = detail
		}
		t.maybeRefresh()
		return
	}
	s := &step{key: key, label: key, status: status, detail: detail}
	t.steps = append(t.steps, s)
	t.index[key] = s
	t.maybeRefresh()
}

func symbolFor(status string) string {
	switch status {
	case "done":
		return "[green]●[/green]"
	case "pending":
		return "[green dim]○[/green dim]"
	case "running":
		return "[cyan]○[/cyan]"
	case "error":
		return "[red]●[/red]"
	case "skipped":
		return "[yellow]○[/yellow]"
	default:
		return " "
	}
}

// Render returns the tree as a markup string (apply via Print). Mirrors
// StepTracker.render using Rich Tree guide characters.
func (t *StepTracker) Render() string {
	var b strings.Builder
	b.WriteString("[cyan]")
	b.WriteString(t.Title)
	b.WriteString("[/cyan]\n")
	for i, s := range t.steps {
		guide := "├── "
		if i == len(t.steps)-1 {
			guide = "└── "
		}
		sym := symbolFor(s.status)
		detail := strings.TrimSpace(s.detail)
		var line string
		if s.status == "pending" {
			if detail != "" {
				line = sym + " [bright_black]" + s.label + " (" + detail + ")[/bright_black]"
			} else {
				line = sym + " [bright_black]" + s.label + "[/bright_black]"
			}
		} else {
			if detail != "" {
				line = sym + " [white]" + s.label + "[/white] [bright_black](" + detail + ")[/bright_black]"
			} else {
				line = sym + " [white]" + s.label + "[/white]"
			}
		}
		b.WriteString(guide)
		b.WriteString(line)
		if i < len(t.steps)-1 {
			b.WriteString("\n")
		}
	}
	return b.String()
}
