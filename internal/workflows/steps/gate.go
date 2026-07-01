// Package steps provides the concrete workflow step implementations that
// self-register into the workflows step registry.
//
// This file is a faithful Go port of
// src/specify_cli/workflows/steps/gate/__init__.py from the Python spec-kit
// CLI: the "gate" step — an interactive human review gate. When running on an
// interactive terminal it prompts the operator to choose an option (e.g.
// approve / reject); when stdin is not a TTY it returns PAUSED so the run can
// be resumed later with `specify workflow resume`. The chosen option is stored
// in output.choice and on_reject controls abort / skip / retry behaviour.
package steps

import (
	"bufio"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/sorins/go-speckit/internal/workflows"
	"github.com/sorins/go-speckit/internal/workflows/expressions"
)

// gateTypeKey is the type: value this step matches in workflow YAML (Python
// GateStep.type_key).
const gateTypeKey = "gate"

// gateMaxShowFileLines is the maximum number of show_file lines rendered at the
// prompt, so a large file cannot flood the terminal before the choice (Python
// GateStep.MAX_SHOW_FILE_LINES).
const gateMaxShowFileLines = 200

// gateControlChars matches control characters except tab: C0 (incl. LF, so an
// embedded newline cannot break the boxed layout), DEL, and C1 (incl. \x9b
// CSI). It is stripped from anything derived from a show_file before it is
// printed — the file's contents and the path itself — so neither can inject
// ANSI/terminal escapes. Mirrors the Python _CONTROL_CHARS regex.
var gateControlChars = regexp.MustCompile(`[\x{0000}-\x{0008}\x{000a}-\x{001f}\x{007f}-\x{009f}]`)

// GateStep is the interactive review gate step.
//
// It embeds workflows.BaseStep for the default Validate/CanResume plumbing and
// overrides Validate with the gate-specific checks. Ported from Python
// GateStep(StepBase).
type GateStep struct {
	workflows.BaseStep
}

// TypeKey returns the step's registry key ("gate").
func (GateStep) TypeKey() string { return gateTypeKey }

func init() {
	workflows.RegisterStep(gateTypeKey, func() workflows.StepBase { return GateStep{} })
}

// Execute runs the gate. Ported from GateStep.execute.
func (s GateStep) Execute(config map[string]any, ctx *workflows.StepContext) (workflows.StepResult, error) {
	var message any = "Review required."
	if v, ok := config["message"]; ok {
		message = v
	}
	if ms, ok := message.(string); ok && strings.Contains(ms, "{{") {
		evaluated, err := expressions.EvaluateExpression(ms, ctx)
		if err != nil {
			return workflows.StepResult{}, err
		}
		message = evaluated
	}

	var options any = []any{"approve", "reject"}
	if v, ok := config["options"]; ok {
		options = v
	}

	var onReject any = "abort"
	if v, ok := config["on_reject"]; ok {
		onReject = v
	}

	var showFile any
	if v, ok := config["show_file"]; ok {
		showFile = v
	}
	if sf, ok := showFile.(string); ok && strings.Contains(sf, "{{") {
		evaluated, err := expressions.EvaluateExpression(sf, ctx)
		if err != nil {
			return workflows.StepResult{}, err
		}
		showFile = evaluated
	}
	// evaluate_expression can return a non-string for a single expression (e.g.
	// a number from a prior step), and a literal non-string is also possible;
	// coerce so it is rendered rather than silently skipped at the prompt.
	var showFileStr *string
	if showFile != nil {
		s := gatePyStr(showFile)
		showFileStr = &s
	}

	output := map[string]any{
		"message":   message,
		"options":   options,
		"on_reject": onReject,
		"show_file": gatePtrOrNil(showFileStr),
		"choice":    nil,
	}

	// Non-interactive: pause for later resume (the file is not read here).
	if !gateStdinIsTTY() {
		return workflows.StepResult{Status: workflows.StepStatusPaused, Output: output}, nil
	}

	// Interactive: prompt the user. show_file contents are folded into the
	// displayed message so the operator can review the referenced material
	// before choosing.
	optList := gateStringOptions(options)
	choice := gatePrompt(gateComposePrompt(message, showFileStr), optList)
	output["choice"] = choice

	if choice == "reject" || choice == "abort" {
		if onReject == "abort" {
			output["aborted"] = true
			return workflows.StepResult{
				Status: workflows.StepStatusFailed,
				Output: output,
				Error:  fmt.Sprintf("Gate rejected by user at step %s", gateRepr(gateConfigID(config))),
			}, nil
		}
		if onReject == "retry" {
			// Pause so the next resume re-executes this gate.
			return workflows.StepResult{Status: workflows.StepStatusPaused, Output: output}, nil
		}
		// on_reject == "skip" → completed, downstream steps decide.
		return workflows.StepResult{Status: workflows.StepStatusCompleted, Output: output}, nil
	}

	return workflows.StepResult{Status: workflows.StepStatusCompleted, Output: output}, nil
}

// gateComposePrompt builds the gate's display text. message may be a non-string
// (e.g. a YAML numeric literal that Execute does not coerce), so it is rendered
// through gatePyStr. When showFile names a file, its contents (read safely, see
// gateReadShowFile) are appended below the message so the operator can review
// the referenced material before choosing. Ported from GateStep._compose_prompt.
func gateComposePrompt(message any, showFile *string) string {
	text := gatePyStr(message)
	if showFile == nil || *showFile == "" {
		return text
	}
	// The path is opened with the original value but displayed stripped, so a
	// path that itself contains escapes cannot spoof the terminal.
	header := gateControlChars.ReplaceAllString(*showFile, "") + ":"
	lines := []string{header}
	for _, line := range gateReadShowFile(*showFile) {
		lines = append(lines, "  "+line)
	}
	body := strings.Join(lines, "\n")
	return text + "\n\n" + body
}

// gatePrompt displays the gate message and prompts for a choice. message may
// span multiple lines (e.g. when review material has been folded in); each line
// is rendered inside the gate box. Ported from GateStep._prompt.
func gatePrompt(message string, options []string) string {
	fmt.Println("\n  ┌─ Gate ─────────────────────────────────────")
	for _, line := range strings.Split(message, "\n") {
		if line != "" {
			fmt.Printf("  │ %s\n", line)
		} else {
			fmt.Println("  │")
		}
	}
	fmt.Println("  │")
	for i, opt := range options {
		fmt.Printf("  │  [%d] %s\n", i+1, opt)
	}
	fmt.Println("  └────────────────────────────────────────────")

	reader := bufio.NewReader(os.Stdin)
	for {
		fmt.Printf("  Choose [1-%d]: ", len(options))
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			// EOFError / KeyboardInterrupt: default to last (usually reject).
			fmt.Println()
			return options[len(options)-1]
		}
		raw := strings.TrimSpace(line)
		if gateIsDigit(raw) {
			// raw is all ASCII digits and non-empty; parse for range check.
			if n, perr := strconv.Atoi(raw); perr == nil && n >= 1 && n <= len(options) {
				return options[n-1]
			}
		}
		// Also accept the option name directly (case-insensitive).
		lowered := strings.ToLower(raw)
		for _, o := range options {
			if strings.ToLower(o) == lowered {
				return o
			}
		}
		fmt.Printf("  Invalid choice. Enter 1-%d or an option name.\n", len(options))
	}
}

// gateReadShowFile returns the lines of showFile for display. It reads at most
// gateMaxShowFileLines lines so a large file cannot flood the prompt, and
// returns a short notice instead of erroring when the file is missing,
// undecodable, or names an invalid path, so a misconfigured show_file never
// breaks the interactive prompt. Control characters are stripped from each line
// so file content cannot inject ANSI escape sequences into the terminal. Ported
// from GateStep._read_show_file.
func gateReadShowFile(showFile string) []string {
	f, err := os.Open(showFile)
	if err != nil {
		// err echoes the (possibly hostile) path, so strip it too.
		return []string{gateControlChars.ReplaceAllString(fmt.Sprintf("(could not read file: %s)", err), "")}
	}
	defer f.Close()

	var lines []string
	truncated := false
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		if len(lines) >= gateMaxShowFileLines {
			truncated = true
			break
		}
		lines = append(lines, gateControlChars.ReplaceAllString(scanner.Text(), ""))
	}
	if serr := scanner.Err(); serr != nil {
		return []string{gateControlChars.ReplaceAllString(fmt.Sprintf("(could not read file: %s)", serr), "")}
	}
	if len(lines) == 0 && !truncated {
		return []string{"(file is empty)"}
	}
	if truncated {
		lines = append(lines, fmt.Sprintf("… (output truncated at %d lines)", gateMaxShowFileLines))
	}
	return lines
}

// Validate checks the gate configuration and returns error messages. Ported
// from GateStep.validate.
func (s GateStep) Validate(config map[string]any) []string {
	errors := s.BaseStep.Validate(config)
	idRepr := gateRepr(gateConfigID(config))

	if _, ok := config["message"]; !ok {
		errors = append(errors, fmt.Sprintf("Gate step %s is missing 'message' field.", idRepr))
	}

	var options any = []any{"approve", "reject"}
	if v, ok := config["options"]; ok {
		options = v
	}
	optList, isList := options.([]any)
	if !isList || len(optList) == 0 {
		errors = append(errors, fmt.Sprintf("Gate step %s: 'options' must be a non-empty list.", idRepr))
	} else if !gateAllStrings(optList) {
		errors = append(errors, fmt.Sprintf("Gate step %s: all options must be strings.", idRepr))
	}

	var onReject any = "abort"
	if v, ok := config["on_reject"]; ok {
		onReject = v
	}
	if onReject != "abort" && onReject != "skip" && onReject != "retry" {
		errors = append(errors, fmt.Sprintf(
			"Gate step %s: 'on_reject' must be 'abort', 'skip', or 'retry'.", idRepr))
	}

	// Only inspect option text when every option is a string; otherwise a
	// non-string option (already reported above) would be mishandled and break
	// validate_workflow's never-raise contract.
	if (onReject == "abort" || onReject == "retry") && isList && gateAllStrings(optList) {
		hasReject := false
		for _, o := range optList {
			l := strings.ToLower(o.(string))
			if l == "reject" || l == "abort" {
				hasReject = true
				break
			}
		}
		if !hasReject {
			errors = append(errors, fmt.Sprintf(
				"Gate step %s: on_reject=%s but options has no 'reject' or 'abort' choice.",
				idRepr, gateRepr(onReject)))
		}
	}
	return errors
}

// gateConfigID mirrors Python config.get("id", "?").
func gateConfigID(config map[string]any) any {
	if v, ok := config["id"]; ok {
		return v
	}
	return "?"
}

// gateStringOptions renders the configured options as a []string for the
// interactive prompt, mirroring Python's use of the (validated) options list.
// Non-string entries are coerced through gatePyStr; a non-list falls back to
// the default approve/reject pair.
func gateStringOptions(options any) []string {
	list, ok := options.([]any)
	if !ok {
		return []string{"approve", "reject"}
	}
	out := make([]string, 0, len(list))
	for _, o := range list {
		if s, isStr := o.(string); isStr {
			out = append(out, s)
		} else {
			out = append(out, gatePyStr(o))
		}
	}
	return out
}

// gateAllStrings reports whether every element of the list is a string.
func gateAllStrings(list []any) bool {
	for _, o := range list {
		if _, ok := o.(string); !ok {
			return false
		}
	}
	return true
}

// gateIsDigit mirrors Python str.isdigit for the ASCII case: true only for a
// non-empty string of ASCII digits.
func gateIsDigit(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// gateStdinIsTTY reports whether stdin is an interactive terminal, mirroring
// Python sys.stdin.isatty(). Stdlib-only via the character-device mode bit.
func gateStdinIsTTY() bool {
	info, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// gatePtrOrNil returns the pointed-to string or nil, so a nil show_file is
// stored as an absent value in the output map (Python None).
func gatePtrOrNil(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// gatePyStr mirrors Python str(v) for the value types produced by YAML loading
// and expression evaluation (None → "None", bool → "True"/"False", numbers,
// strings, and list/dict via repr of their elements).
func gatePyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return x
	case float32:
		return gateFloatStr(float64(x))
	case float64:
		return gateFloatStr(x)
	case []any:
		var sb strings.Builder
		sb.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString(gateRepr(e))
		}
		sb.WriteByte(']')
		return sb.String()
	case map[string]any:
		var sb strings.Builder
		sb.WriteByte('{')
		first := true
		for k, val := range x {
			if !first {
				sb.WriteString(", ")
			}
			first = false
			sb.WriteString(gateRepr(k))
			sb.WriteString(": ")
			sb.WriteString(gateRepr(val))
		}
		sb.WriteByte('}')
		return sb.String()
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.FormatUint(rv.Uint(), 10)
	}
	return fmt.Sprintf("%v", v)
}

// gateRepr mirrors Python repr(v) for the value types seen here (the !r
// conversions in the Python step's error/validation messages).
func gateRepr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return "'" + t + "'"
	case bool:
		if t {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float32:
		return gateFloatStr(float64(t))
	case float64:
		return gateFloatStr(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// gateFloatStr renders a float the way Python str()/repr() does for the common
// cases: an integral value keeps a trailing ".0".
func gateFloatStr(f float64) string {
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eEnN") {
		s += ".0"
	}
	return s
}
