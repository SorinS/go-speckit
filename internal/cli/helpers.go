package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// errExit carries a process exit code up to main, mirroring typer.Exit(code).
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit %d", e.code) }

// Code returns the exit code.
func (e exitError) Code() int { return e.code }

func errExit(code int) error { return exitError{code: code} }

// orderedFeatures marshals the --features --json payload with the features map
// keys in insertion order (Go maps would otherwise sort them).
type orderedFeatures struct {
	Version  string
	Features orderedBoolMap
}

func (o *orderedFeatures) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("{\n  \"version\": ")
	v, _ := json.Marshal(o.Version)
	b.Write(v)
	b.WriteString(",\n  \"features\": ")
	feat, err := o.Features.marshalIndented(2)
	if err != nil {
		return nil, err
	}
	b.Write(feat)
	b.WriteString("\n}")
	return b.Bytes(), nil
}

// orderedBoolMap is an insertion-ordered string→bool map.
type orderedBoolMap struct {
	keys []string
	vals map[string]bool
}

func (m *orderedBoolMap) set(k string, v bool) {
	if m.vals == nil {
		m.vals = map[string]bool{}
	}
	if _, ok := m.vals[k]; !ok {
		m.keys = append(m.keys, k)
	}
	m.vals[k] = v
}

// marshalIndented renders the map as a JSON object indented to match Python's
// json.dumps(indent=2) at the given base indent (in spaces).
func (m *orderedBoolMap) marshalIndented(base int) ([]byte, error) {
	pad := strings.Repeat(" ", base)
	inner := strings.Repeat(" ", base+2)
	var b bytes.Buffer
	b.WriteString("{\n")
	for i, k := range m.keys {
		key, _ := json.Marshal(k)
		b.WriteString(inner)
		b.Write(key)
		b.WriteString(": ")
		if m.vals[k] {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
		if i < len(m.keys)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString(pad)
	b.WriteString("}")
	return b.Bytes(), nil
}

// platformName mirrors Python platform.system() (title-cased OS name).
func platformName() string {
	switch runtime.GOOS {
	case "darwin":
		return "Darwin"
	case "linux":
		return "Linux"
	case "windows":
		return "Windows"
	default:
		return strings.Title(runtime.GOOS) //nolint:staticcheck
	}
}

// osVersion mirrors Python platform.version(). Best-effort: on unix this is
// `uname -v`; empty on failure.
func osVersion() string {
	if runtime.GOOS == "windows" {
		return ""
	}
	out, err := exec.Command("uname", "-v").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
