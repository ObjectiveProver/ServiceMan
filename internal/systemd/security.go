package systemd

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"

	"serviceman/internal/config"
)

// UnitFiles is the text of a unit's file and its drop-ins (systemctl cat).
func UnitFiles(scope config.Scope, unit string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ShowTimeout)
	defer cancel()
	return run(exec.CommandContext(ctx, "systemctl", append(scopeArgs(scope), "cat", "--no-pager", "--", unit)...))
}

// Security is systemd's rating of how a unit's settings confine its program.
type Security struct {
	Exposure float64 // 0 to 10
	Rating   string  // e.g. "UNSAFE"
	Checks   []SecurityCheck
}

// SecurityCheck is one setting that counts.
type SecurityCheck struct {
	Name, Description string
	Good              bool    // the setting is as tight as it can be
	Exposure          float64 // what it adds otherwise
}

var reExposure = regexp.MustCompile(`exposure level for .*: +(\d+(?:\.\d+)?) +([A-Z]+)`)

// ShowSecurity is systemd-analyze security for a unit. The checks that don't
// apply to it are left out; the ones that add the most come first.
func ShowSecurity(scope config.Scope, unit string) (Security, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ShowTimeout)
	defer cancel()
	analyze := func(more ...string) (string, error) {
		return run(exec.CommandContext(ctx, "systemd-analyze", append(append(append(scopeArgs(scope), "security", "--no-pager"), more...), "--", unit)...))
	}
	// The JSON has the checks, and only the table the result.
	table := make(chan string, 1)
	go func() {
		out, _ := analyze()
		table <- out
	}()
	out, err := analyze("--json=short")
	overall := <-table
	if err != nil {
		return Security{}, err
	}
	var checks []struct {
		Set               *bool
		Name, Description string
		Exposure          *string
	}
	if err := json.Unmarshal([]byte(out), &checks); err != nil {
		return Security{}, fmt.Errorf("systemd-analyze security: %w", err)
	}
	var s Security
	m := reExposure.FindStringSubmatch(overall)
	if m == nil {
		return s, fmt.Errorf("systemd-analyze gave no rating for %s", unit)
	}
	s.Exposure, _ = strconv.ParseFloat(m[1], 64)
	s.Rating = m[2]
	for _, c := range checks {
		if c.Set == nil {
			continue
		}
		k := SecurityCheck{Name: c.Name, Description: c.Description, Good: *c.Set}
		if c.Exposure != nil {
			k.Exposure, _ = strconv.ParseFloat(*c.Exposure, 64)
		}
		s.Checks = append(s.Checks, k)
	}
	slices.SortStableFunc(s.Checks, func(a, b SecurityCheck) int { return cmp.Compare(b.Exposure, a.Exposure) })
	return s, nil
}
