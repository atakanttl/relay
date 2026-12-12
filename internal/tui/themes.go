package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Theme defines a semantic color palette for the relay TUI.
type Theme struct {
	ID       string
	Label    string
	Light    bool
	PillFG   lipgloss.Color // high-contrast text color on bright pills
	Surface0 lipgloss.Color // subtle active-row / chip background
	Surface1 lipgloss.Color // inactive border
	Overlay0 lipgloss.Color // muted text / dividers
	Subtext  lipgloss.Color // secondary text
	Text     lipgloss.Color // primary text
	Mauve    lipgloss.Color // primary brand / focused border
	Blue     lipgloss.Color // active tab / accent
	Sky      lipgloss.Color // headless badge / aliases
	Teal     lipgloss.Color // codex / worktree badge
	Green    lipgloss.Color // alive / default / success
	Peach    lipgloss.Color // effort pill / claude / warnings
	Red      lipgloss.Color // exited / errors
	Lavender lipgloss.Color // section headers / opencode
}

var themeOrder = []string{
	"catppuccin-mocha",
	"catppuccin-latte",
	"tokyo-night",
	"gruvbox-dark",
	"nord",
	"github-light",
}

var themes = map[string]Theme{
	"catppuccin-mocha": {
		ID:       "catppuccin-mocha",
		Label:    "Catppuccin Mocha (dark)",
		Light:    false,
		PillFG:   lipgloss.Color("#1e1e2e"),
		Surface0: lipgloss.Color("#313244"),
		Surface1: lipgloss.Color("#45475a"),
		Overlay0: lipgloss.Color("#6c7086"),
		Subtext:  lipgloss.Color("#a6adc8"),
		Text:     lipgloss.Color("#cdd6f4"),
		Mauve:    lipgloss.Color("#cba6f7"),
		Blue:     lipgloss.Color("#89b4fa"),
		Sky:      lipgloss.Color("#89dceb"),
		Teal:     lipgloss.Color("#94e2d5"),
		Green:    lipgloss.Color("#a6e3a1"),
		Peach:    lipgloss.Color("#fab387"),
		Red:      lipgloss.Color("#f38ba8"),
		Lavender: lipgloss.Color("#b4befe"),
	},
	"catppuccin-latte": {
		ID:       "catppuccin-latte",
		Label:    "Catppuccin Latte (light)",
		Light:    true,
		PillFG:   lipgloss.Color("#eff1f5"),
		Surface0: lipgloss.Color("#dce0e8"),
		Surface1: lipgloss.Color("#bcc0cc"),
		Overlay0: lipgloss.Color("#7c7f93"),
		Subtext:  lipgloss.Color("#5c5f77"),
		Text:     lipgloss.Color("#4c4f69"),
		Mauve:    lipgloss.Color("#8839ef"),
		Blue:     lipgloss.Color("#1e66f5"),
		Sky:      lipgloss.Color("#04a5e5"),
		Teal:     lipgloss.Color("#179299"),
		Green:    lipgloss.Color("#40a02b"),
		Peach:    lipgloss.Color("#fe640b"),
		Red:      lipgloss.Color("#d20f39"),
		Lavender: lipgloss.Color("#7287fd"),
	},
	"tokyo-night": {
		ID:       "tokyo-night",
		Label:    "Tokyo Night (dark)",
		Light:    false,
		PillFG:   lipgloss.Color("#1a1b26"),
		Surface0: lipgloss.Color("#292e42"),
		Surface1: lipgloss.Color("#3b4261"),
		Overlay0: lipgloss.Color("#565f89"),
		Subtext:  lipgloss.Color("#a9b1d6"),
		Text:     lipgloss.Color("#c0caf5"),
		Mauve:    lipgloss.Color("#bb9af7"),
		Blue:     lipgloss.Color("#7aa2f7"),
		Sky:      lipgloss.Color("#7dcfff"),
		Teal:     lipgloss.Color("#1abc9c"),
		Green:    lipgloss.Color("#9ece6a"),
		Peach:    lipgloss.Color("#ff9e64"),
		Red:      lipgloss.Color("#f7768e"),
		Lavender: lipgloss.Color("#9d7cd8"),
	},
	"gruvbox-dark": {
		ID:       "gruvbox-dark",
		Label:    "Gruvbox Dark (dark)",
		Light:    false,
		PillFG:   lipgloss.Color("#282828"),
		Surface0: lipgloss.Color("#3c3836"),
		Surface1: lipgloss.Color("#504945"),
		Overlay0: lipgloss.Color("#7c6f64"),
		Subtext:  lipgloss.Color("#bdae93"),
		Text:     lipgloss.Color("#ebdbb2"),
		Mauve:    lipgloss.Color("#d3869b"),
		Blue:     lipgloss.Color("#83a598"),
		Sky:      lipgloss.Color("#8ec07c"),
		Teal:     lipgloss.Color("#689d6a"),
		Green:    lipgloss.Color("#b8bb26"),
		Peach:    lipgloss.Color("#fe8019"),
		Red:      lipgloss.Color("#fb4934"),
		Lavender: lipgloss.Color("#fabd2f"),
	},
	"nord": {
		ID:       "nord",
		Label:    "Nord (dark)",
		Light:    false,
		PillFG:   lipgloss.Color("#2e3440"),
		Surface0: lipgloss.Color("#3b4252"),
		Surface1: lipgloss.Color("#4c566a"),
		Overlay0: lipgloss.Color("#616e88"),
		Subtext:  lipgloss.Color("#d8dee9"),
		Text:     lipgloss.Color("#eceff4"),
		Mauve:    lipgloss.Color("#b48ead"),
		Blue:     lipgloss.Color("#81a1c1"),
		Sky:      lipgloss.Color("#88c0d0"),
		Teal:     lipgloss.Color("#8fbcbb"),
		Green:    lipgloss.Color("#a3be8c"),
		Peach:    lipgloss.Color("#d08770"),
		Red:      lipgloss.Color("#bf616a"),
		Lavender: lipgloss.Color("#5e81ac"),
	},
	"github-light": {
		ID:       "github-light",
		Label:    "GitHub Light (light)",
		Light:    true,
		PillFG:   lipgloss.Color("#ffffff"),
		Surface0: lipgloss.Color("#eaeef2"),
		Surface1: lipgloss.Color("#d0d7de"),
		Overlay0: lipgloss.Color("#6e7781"),
		Subtext:  lipgloss.Color("#57606a"),
		Text:     lipgloss.Color("#24292f"),
		Mauve:    lipgloss.Color("#8250df"),
		Blue:     lipgloss.Color("#0969da"),
		Sky:      lipgloss.Color("#0550ae"),
		Teal:     lipgloss.Color("#1b7c83"),
		Green:    lipgloss.Color("#1a7f37"),
		Peach:    lipgloss.Color("#bc4c00"),
		Red:      lipgloss.Color("#cf222e"),
		Lavender: lipgloss.Color("#6639ba"),
	},
}

func lookupTheme(id string) Theme {
	key := strings.ToLower(strings.TrimSpace(id))
	if t, ok := themes[key]; ok {
		return t
	}
	return themes[themeOrder[0]]
}

func nextThemeID(current string) string {
	key := strings.ToLower(strings.TrimSpace(current))
	for i, id := range themeOrder {
		if id == key {
			return themeOrder[(i+1)%len(themeOrder)]
		}
	}
	return themeOrder[1]
}

type themeStyles struct {
	theme            Theme
	logo             lipgloss.Style
	activeTab        lipgloss.Style
	inactiveTab      lipgloss.Style
	backendHC        lipgloss.Style
	backendHL        lipgloss.Style
	box              lipgloss.Style
	focusedBox       lipgloss.Style
	selectedRow      lipgloss.Style
	activeRowBg      lipgloss.Style
	dim              lipgloss.Style
	muted            lipgloss.Style
	accent           lipgloss.Style
	section          lipgloss.Style
	warn             lipgloss.Style
	err              lipgloss.Style
	effortActivePill lipgloss.Style
	effortIdlePill   lipgloss.Style
	keycap           lipgloss.Style
	keyDesc          lipgloss.Style
	alivePill        lipgloss.Style
	exitedPill       lipgloss.Style
	wtBadge          lipgloss.Style
}

func buildStyles(t Theme) themeStyles {
	return themeStyles{
		theme: t,
		logo: lipgloss.NewStyle().
			Bold(true).
			Foreground(t.PillFG).
			Background(t.Mauve).
			Padding(0, 1),
		activeTab: lipgloss.NewStyle().
			Bold(true).
			Foreground(t.PillFG).
			Background(t.Blue).
			Padding(0, 2),
		inactiveTab: lipgloss.NewStyle().
			Foreground(t.Subtext).
			Background(t.Surface0).
			Padding(0, 2),
		backendHC: lipgloss.NewStyle().
			Bold(true).
			Foreground(t.PillFG).
			Background(t.Green).
			Padding(0, 1),
		backendHL: lipgloss.NewStyle().
			Bold(true).
			Foreground(t.PillFG).
			Background(t.Sky).
			Padding(0, 1),
		box: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(t.Surface1).
			Padding(0, 2),
		focusedBox: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(t.Mauve).
			Padding(0, 2),
		selectedRow: lipgloss.NewStyle().
			Bold(true).
			Foreground(t.Green),
		activeRowBg: lipgloss.NewStyle().
			Background(t.Surface0).
			Foreground(t.Text).
			Bold(true),
		dim: lipgloss.NewStyle().
			Foreground(t.Subtext),
		muted: lipgloss.NewStyle().
			Foreground(t.Overlay0),
		accent: lipgloss.NewStyle().
			Foreground(t.Blue).
			Bold(true),
		section: lipgloss.NewStyle().
			Foreground(t.Lavender).
			Bold(true),
		warn: lipgloss.NewStyle().
			Foreground(t.Peach).
			Bold(true),
		err: lipgloss.NewStyle().
			Foreground(t.Red).
			Bold(true),
		effortActivePill: lipgloss.NewStyle().
			Bold(true).
			Foreground(t.PillFG).
			Background(t.Peach).
			Padding(0, 1),
		effortIdlePill: lipgloss.NewStyle().
			Foreground(t.Subtext).
			Background(t.Surface0).
			Padding(0, 1),
		keycap: lipgloss.NewStyle().
			Bold(true).
			Foreground(t.Text).
			Background(t.Surface0).
			Padding(0, 1),
		keyDesc: lipgloss.NewStyle().
			Foreground(t.Subtext),
		alivePill: lipgloss.NewStyle().
			Bold(true).
			Foreground(t.Green),
		exitedPill: lipgloss.NewStyle().
			Bold(true).
			Foreground(t.Red),
		wtBadge: lipgloss.NewStyle().
			Foreground(t.Teal),
	}
}

func (s themeStyles) brandAccent(brand string) (string, lipgloss.Color) {
	switch brand {
	case "pi":
		return "◆", s.theme.Mauve
	case "codex":
		return "◈", s.theme.Teal
	case "claude":
		return "✦", s.theme.Peach
	case "agy":
		return "✧", s.theme.Sky
	case "opencode":
		return "◇", s.theme.Lavender
	default:
		return "•", s.theme.Blue
	}
}

func (s themeStyles) renderKeyHint(key, desc string) string {
	return s.keycap.Render(key) + " " + s.keyDesc.Render(desc)
}
