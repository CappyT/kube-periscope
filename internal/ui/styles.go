package ui

import "github.com/charmbracelet/lipgloss"

// Theme is the palette of the UI. Colors are lipgloss colors: ANSI 256
// numbers ("39") or hex ("#5fafff").
type Theme struct {
	Accent    lipgloss.Color // highlights, selection, active tab
	Dim       lipgloss.Color // secondary text
	Border    lipgloss.Color // box borders
	OK        lipgloss.Color
	Error     lipgloss.Color
	Warning   lipgloss.Color
	Key       lipgloss.Color // YAML keys, key hints
	Text      lipgloss.Color // regular text on bars and buttons
	OnAccent  lipgloss.Color // text drawn on the accent color
	Bar       lipgloss.Color // top and status bar background
	BarText   lipgloss.Color // text on the bars
	Surface   lipgloss.Color // buttons, top bar items, selected rows
	TabBg     lipgloss.Color // inactive tabs
	Section   lipgloss.Color // sidebar section titles
	ButtonOn  lipgloss.Color // pressed toolbar buttons, visual selection
	String    lipgloss.Color // editor: strings
	Number    lipgloss.Color // editor: numbers
	Anchor    lipgloss.Color // editor: anchors and aliases
	LineNo    lipgloss.Color // editor: line numbers
	Match     lipgloss.Color // editor: search matches background
	DiffAdd   lipgloss.Color
	DiffDel   lipgloss.Color
	DiffHunk  lipgloss.Color
	PodColors []lipgloss.Color // logs: pod and container prefixes
}

// Themes are the built-in palettes, chosen with theme.name in the
// configuration.
var Themes = map[string]Theme{
	"default": {
		Accent: "39", Dim: "243", Border: "238", OK: "78", Error: "203", Warning: "214", Key: "117",
		Text: "252", OnAccent: "16", Bar: "235", BarText: "250", Surface: "237", TabBg: "236",
		Section: "250", ButtonOn: "24", String: "150", Number: "176", Anchor: "180", LineNo: "239",
		Match: "58", DiffAdd: "78", DiffDel: "203", DiffHunk: "75",
		PodColors: []lipgloss.Color{"81", "214", "141", "78", "204", "221", "117", "209", "183", "150"},
	},
	// light is for terminals with a light background.
	"light": {
		Accent: "25", Dim: "245", Border: "250", OK: "28", Error: "160", Warning: "130", Key: "24",
		Text: "235", OnAccent: "231", Bar: "254", BarText: "238", Surface: "252", TabBg: "253",
		Section: "238", ButtonOn: "153", String: "28", Number: "90", Anchor: "94", LineNo: "248",
		Match: "229", DiffAdd: "28", DiffDel: "160", DiffHunk: "25",
		PodColors: []lipgloss.Color{"25", "130", "90", "28", "161", "94", "31", "166", "55", "64"},
	},
	// mono uses only the terminal's own colors and attributes.
	"mono": {
		Accent: "4", Dim: "8", Border: "8", OK: "2", Error: "1", Warning: "3", Key: "6",
		Text: "7", OnAccent: "0", Bar: "0", BarText: "7", Surface: "8", TabBg: "0",
		Section: "7", ButtonOn: "4", String: "2", Number: "5", Anchor: "3", LineNo: "8",
		Match: "3", DiffAdd: "2", DiffDel: "1", DiffHunk: "6",
		PodColors: []lipgloss.Color{"6", "3", "5", "2", "1", "4"},
	},
}

var theme Theme

var (
	colAccent, colDim, colBorder, colOK, colErr, colWarn, colKey, colText, colDark lipgloss.Color

	styleAccent, styleDim, styleTitle, styleErr, styleWarn, styleOK, styleBold, styleYKey, styleMatch lipgloss.Style

	styleSection, styleHeader, styleSorted lipgloss.Style

	styleSelected, styleSelFocus lipgloss.Style

	styleTabActive, styleTabInactive, styleTabClose lipgloss.Style

	styleTop, styleTopName, styleTopItem, styleRO lipgloss.Style

	styleBar, styleMode, stylePref, styleBarKy lipgloss.Style

	styleButton, styleButtonOn lipgloss.Style

	styleDiffAdd, styleDiffDel, styleDiffHunk lipgloss.Style
)

func init() { applyTheme(Themes["default"]) }

// applyTheme sets the palette and rebuilds every style from it.
func applyTheme(t Theme) {
	theme = t
	colAccent, colDim, colBorder = t.Accent, t.Dim, t.Border
	colOK, colErr, colWarn, colKey = t.OK, t.Error, t.Warning, t.Key
	colText, colDark = t.Text, t.OnAccent

	styleAccent = lipgloss.NewStyle().Foreground(colAccent)
	styleDim = lipgloss.NewStyle().Foreground(colDim)
	styleTitle = lipgloss.NewStyle().Foreground(colAccent).Bold(true)
	styleErr = lipgloss.NewStyle().Foreground(colErr)
	styleWarn = lipgloss.NewStyle().Foreground(colWarn)
	styleOK = lipgloss.NewStyle().Foreground(colOK)
	styleBold = lipgloss.NewStyle().Bold(true)
	styleYKey = lipgloss.NewStyle().Foreground(colKey)
	styleMatch = lipgloss.NewStyle().Background(colWarn).Foreground(colDark)

	styleSection = lipgloss.NewStyle().Foreground(t.Section).Bold(true)
	styleHeader = lipgloss.NewStyle().Foreground(colDim).Bold(true)
	styleSorted = lipgloss.NewStyle().Foreground(colAccent).Bold(true)

	styleSelected = lipgloss.NewStyle().Background(t.Surface).Bold(true)
	styleSelFocus = lipgloss.NewStyle().Background(colAccent).Foreground(colDark).Bold(true)

	styleTabActive = lipgloss.NewStyle().Background(colAccent).Foreground(colDark).Bold(true)
	styleTabInactive = lipgloss.NewStyle().Background(t.TabBg).Foreground(t.BarText)
	styleTabClose = lipgloss.NewStyle().Background(t.TabBg).Foreground(colDim)

	styleTop = lipgloss.NewStyle().Background(t.Bar).Foreground(t.BarText)
	styleTopName = lipgloss.NewStyle().Background(colAccent).Foreground(colDark).Bold(true)
	styleTopItem = lipgloss.NewStyle().Background(t.Surface).Foreground(colText)
	styleRO = lipgloss.NewStyle().Background(colWarn).Foreground(colDark).Bold(true)

	styleBar = lipgloss.NewStyle().Background(t.Bar).Foreground(t.BarText)
	styleMode = lipgloss.NewStyle().Background(colAccent).Foreground(colDark).Bold(true).Padding(0, 1)
	stylePref = lipgloss.NewStyle().Background(colWarn).Foreground(colDark).Bold(true).Padding(0, 1)
	styleBarKy = lipgloss.NewStyle().Background(t.Bar).Foreground(colAccent).Bold(true)

	styleButton = lipgloss.NewStyle().Background(t.Surface).Foreground(colText)
	styleButtonOn = lipgloss.NewStyle().Background(t.ButtonOn).Foreground(colText).Bold(true)

	styleDiffAdd = lipgloss.NewStyle().Foreground(t.DiffAdd)
	styleDiffDel = lipgloss.NewStyle().Foreground(t.DiffDel)
	styleDiffHunk = lipgloss.NewStyle().Foreground(t.DiffHunk)

	buildEditorStyles()
	if len(t.PodColors) > 0 {
		podColors = t.PodColors
	}
}
