// Package ui holds the look and feel shared by every tool: theme, table,
// confirmation dialog and key bindings.
package ui

import (
	"os"
	"strings"

	"charm.land/lipgloss/v2"
)

// Theme is the set of styles every screen uses.
type Theme struct {
	Title    lipgloss.Style
	Header   lipgloss.Style
	Selected lipgloss.Style
	Dim      lipgloss.Style
	Warn     lipgloss.Style
	Danger   lipgloss.Style
}

// NewTheme returns the styles for a dark or light background. When NO_COLOR is
// set, only bold, faint and reverse are used. State is never shown by color
// alone: the selected row also starts with ">".
func NewTheme(dark bool) Theme {
	if os.Getenv("NO_COLOR") != "" {
		return Theme{
			Title:    lipgloss.NewStyle().Bold(true),
			Header:   lipgloss.NewStyle().Bold(true),
			Selected: lipgloss.NewStyle().Bold(true),
			Dim:      lipgloss.NewStyle().Faint(true),
			Warn:     lipgloss.NewStyle().Bold(true),
			Danger:   lipgloss.NewStyle().Bold(true),
		}
	}
	ld := lipgloss.LightDark(dark)
	c := lipgloss.Color
	return Theme{
		Title:    lipgloss.NewStyle().Bold(true).Foreground(ld(c("#5A32A3"), c("#B794F6"))),
		Header:   lipgloss.NewStyle().Bold(true).Foreground(ld(c("#444444"), c("#CCCCCC"))),
		Selected: lipgloss.NewStyle().Bold(true).Foreground(ld(c("#000000"), c("#FFFFFF"))).Background(ld(c("#D6E4FF"), c("#2F3B55"))),
		Dim:      lipgloss.NewStyle().Foreground(ld(c("#767676"), c("#8A8A8A"))),
		Warn:     lipgloss.NewStyle().Foreground(ld(c("#9A5B00"), c("#F0B84A"))),
		Danger:   lipgloss.NewStyle().Bold(true).Foreground(ld(c("#B00020"), c("#FF6B6B"))),
	}
}

// ThemeOverride reads the value of SHELLTOOLS_THEME. ok is false when the
// value is not "light" or "dark", meaning the terminal should be asked instead.
func ThemeOverride(value string) (dark, ok bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "dark":
		return true, true
	case "light":
		return false, true
	}
	return false, false
}
