package ui

import "charm.land/bubbles/v2/key"

// Keys are the bindings every tool shares.
type Keys struct {
	Up, Down, Filter, Toggle, Enter, Refresh, Help, Quit key.Binding
}

// DefaultKeys returns the shared bindings from ARCHITECTURE.
func DefaultKeys() Keys {
	return Keys{
		Up:      key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "up")),
		Down:    key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "down")),
		Filter:  key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter")),
		Toggle:  key.NewBinding(key.WithKeys("space"), key.WithHelp("space", "tick")),
		Enter:   key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "select")),
		Refresh: key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh")),
		Help:    key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "help")),
		Quit:    key.NewBinding(key.WithKeys("q", "ctrl+c"), key.WithHelp("q", "quit")),
	}
}
