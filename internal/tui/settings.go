package tui

import (
	"fmt"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/Taki7980/reelvault/internal/config"
)

type settingRow struct {
	label string
	value string
	help  string
}

func (m Model) mainSettingsRows() []settingRow {
	dest := m.destDir
	if dest == "" {
		dest = "(not set)"
	}
	speed := "Balanced"
	switch config.NormalizeMode(m.cfg.Mode) {
	case "safe":
		speed = "Safe"
	case "fast":
		speed = "Fast"
	}
	return []settingRow{
		{
			label: "Save folder",
			value: middleTruncateWidth(dest, 34),
			help:  "Default folder where downloaded accounts are stored.",
		},
		{
			label: "Download speed",
			value: speed,
			help:  "Balanced works well for most runs. Safe is slower to avoid rate limits.",
		},
		{
			label: "Save as",
			value: m.formatLabel(),
			help:  "Keep normal folders on disk or pack each download into a ZIP file.",
		},
		{
			label: "Skip duplicate reels",
			value: onOffText(m.cfg.DedupeReels),
			help:  "Avoid saving the same video twice when it appears in both Posts and Reels.",
		},
		{
			label: "Save file list",
			value: onOffText(m.cfg.WriteManifest),
			help:  "Write a manifest JSON file listing every saved item and checksum.",
		},
		{
			label: "Save audio tracks",
			value: onOffText(m.cfg.ExtractAudio),
			help:  "Also extract MP3 audio from videos (optional, uses ffmpeg if installed).",
		},
		{
			label: "Save captions in files",
			value: onOffText(m.cfg.EmbedMetadata),
			help:  "Write caption and date metadata into saved media (uses exiftool if installed).",
		},
		{
			label: "No color mode",
			value: onOffText(m.cfg.NoColor),
			help:  "Disable terminal colors and use plain text symbols only.",
		},
		{
			label: "Advanced",
			value: "Open >",
			help:  "Folder layout, workers, delay, hard links, TLS fingerprint, proxy, yt-dlp, transcribe.",
		},
	}
}

func (m Model) advancedSettingsRows() []settingRow {
	proxyVal := "None"
	if strings.TrimSpace(m.cfg.ProxyURL) != "" {
		proxyVal = middleTruncateWidth(m.cfg.ProxyURL, 28)
	}
	return []settingRow{
		{
			label: "Folder layout",
			value: m.layoutLabel(),
			help:  "How files are organized inside each account folder.",
		},
		{
			label: "Simultaneous downloads",
			value: fmt.Sprintf("%d", m.cfg.MaxWorkers),
			help:  "How many files download at the same time (1 to 8).",
		},
		{
			label: "Pause between requests",
			value: fmt.Sprintf("%.1fs", m.cfg.DelaySeconds),
			help:  "Wait time between Instagram page requests to stay gentle on limits.",
		},
		{
			label: "Hard links for duplicates",
			value: onOffText(m.cfg.HardlinkDedupe),
			help:  "Link identical files on disk instead of storing duplicate copies.",
		},
		{
			label: "Browser TLS fingerprint",
			value: onOffText(m.cfg.TLSFingerprint),
			help:  "Match Chrome network handshake to reduce Instagram blocks.",
		},
		{
			label: "Proxy server",
			value: proxyVal,
			help:  "Optional HTTP or SOCKS proxy URL for all Instagram requests.",
		},
		{
			label: "yt-dlp backup",
			value: onOffText(m.cfg.UseYTDLPFallback),
			help:  "Fall back to yt-dlp if Instagram rejects a video URL (optional tool).",
		},
		{
			label: "Transcribe speech",
			value: onOffText(m.cfg.Transcribe),
			help:  "Create searchable text transcripts from videos using Whisper (optional tool).",
		},
	}
}

func onOffText(v bool) string {
	if v {
		return "[x] On"
	}
	return "[ ] Off"
}

func (m Model) handleSettingsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if m.settingsEditProxy {
		switch key {
		case "esc":
			m.settingsEditProxy = false
			m.proxyInput.Blur()
			return m, nil
		case "enter":
			m.cfg.ProxyURL = strings.TrimSpace(m.proxyInput.Value())
			m.settingsEditProxy = false
			m.proxyInput.Blur()
			m.rebuildClient()
			m.saveSettingsFeedback()
			return m, nil
		}
		var cmd tea.Cmd
		m.proxyInput, cmd = m.proxyInput.Update(msg)
		return m, cmd
	}

	if m.settingsAdvanced {
		rows := m.advancedSettingsRows()
		switch key {
		case "esc":
			m.settingsAdvanced = false
			m.settingsCursor = len(m.mainSettingsRows()) - 1
			m.settingsMsg = ""
			m.settingsErr = ""
			return m, nil
		case "up", "k":
			if m.settingsCursor > 0 {
				m.settingsCursor--
			}
		case "down", "j":
			if m.settingsCursor < len(rows)-1 {
				m.settingsCursor++
			}
		case "enter", "space", " ":
			switch m.settingsCursor {
			case 0:
				m.cycleLayout()
			case 1:
				m.cfg.MaxWorkers++
				if m.cfg.MaxWorkers > 8 {
					m.cfg.MaxWorkers = 1
				}
			case 2:
				m.cfg.DelaySeconds += 0.5
				if m.cfg.DelaySeconds > 5.0 {
					m.cfg.DelaySeconds = 0.0
				}
				m.rebuildClient()
			case 3:
				m.cfg.HardlinkDedupe = !m.cfg.HardlinkDedupe
			case 4:
				m.cfg.TLSFingerprint = !m.cfg.TLSFingerprint
				m.rebuildClient()
			case 5:
				m.settingsEditProxy = true
				m.proxyInput.SetValue(m.cfg.ProxyURL)
				m.proxyInput.CursorEnd()
				m.proxyInput.Focus()
				m.settingsMsg = ""
				m.settingsErr = ""
				return m, nil
			case 6:
				m.cfg.UseYTDLPFallback = !m.cfg.UseYTDLPFallback
			case 7:
				m.cfg.Transcribe = !m.cfg.Transcribe
			}
			m.saveSettingsFeedback()
		}
		return m, nil
	}

	rows := m.mainSettingsRows()
	switch key {
	case "esc":
		m.scr = screenHome
		m.focusHomeInput()
		return m, nil
	case "up", "k":
		if m.settingsCursor > 0 {
			m.settingsCursor--
		}
	case "down", "j":
		if m.settingsCursor < len(rows)-1 {
			m.settingsCursor++
		}
	case "enter", " ":
		switch m.settingsCursor {
		case 0:
			m.browserPurpose = "settings_dest"
			m.browser = m.openFolderBrowser("Choose Save Folder", m.destDir)
			m.scr = screenDriveBrowser
			return m, nil
		case 1:
			switch config.NormalizeMode(m.cfg.Mode) {
			case "safe":
				m.cfg.Mode = "balanced"
			case "balanced":
				m.cfg.Mode = "fast"
			default:
				m.cfg.Mode = "safe"
			}
			w, d, _ := config.ModePreset(m.cfg.Mode)
			m.cfg.MaxWorkers = w
			m.cfg.DelaySeconds = d
			m.rebuildClient()
		case 2:
			m.cfg.NoZip = !m.cfg.NoZip
		case 3:
			m.cfg.DedupeReels = !m.cfg.DedupeReels
		case 4:
			m.cfg.WriteManifest = !m.cfg.WriteManifest
		case 5:
			m.cfg.ExtractAudio = !m.cfg.ExtractAudio
		case 6:
			m.cfg.EmbedMetadata = !m.cfg.EmbedMetadata
		case 7:
			m.cfg.NoColor = !m.cfg.NoColor
			m.rebuildTheme(m.cfg.NoColor || os.Getenv("NO_COLOR") != "")
		case 8:
			m.settingsAdvanced = true
			m.settingsCursor = 0
			m.settingsMsg = ""
			m.settingsErr = ""
			return m, nil
		}
		m.saveSettingsFeedback()
	}
	return m, nil
}

func (m *Model) saveSettingsFeedback() {
	if err := m.saveConfig(); err != nil {
		m.settingsMsg = ""
		m.settingsErr = "Could not save: " + err.Error()
	} else {
		m.settingsErr = ""
		m.settingsMsg = "Saved."
	}
}

func (m Model) viewSettings(width, height int) string {
	title := "ReelVault / Settings"
	rows := m.mainSettingsRows()
	if m.settingsAdvanced {
		title = "ReelVault / Settings / Advanced"
		rows = m.advancedSettingsRows()
	}
	header := m.theme.RenderHeader(title, "", width)

	var body []string
	body = append(body, m.theme.RenderDivider(width))

	if m.settingsEditProxy {
		m.proxyInput.SetWidth(maxInt(width-6, 16))
		body = append(body, m.theme.Primary.Render("Proxy address (leave empty for none):"))
		body = append(body, truncateWidth(m.proxyInput.View(), width))
		body = append(body, "")
		body = append(body, m.theme.Dim.Render(truncateWidth("Example: http://127.0.0.1:8080 or socks5://127.0.0.1:1080", width)))
		footer := m.theme.RenderKeyHints(width, "Enter", "save", "Esc", "cancel")
		return composeScreen(header, body, footer, height)
	}

	cursor := m.settingsCursor
	if cursor >= len(rows) {
		cursor = len(rows) - 1
	}
	if cursor < 0 {
		cursor = 0
	}

	// Reserve lines below list: divider(1) + explanation(1) + optional status(1)
	reservedBelow := 2
	if m.settingsMsg != "" || m.settingsErr != "" {
		reservedBelow = 3
	}
	maxList := maxInt(height-3-len(body)-reservedBelow, 3)
	start := 0
	if len(rows) > maxList {
		if cursor >= maxList {
			start = cursor - maxList + 1
		}
		if start > len(rows)-maxList {
			start = len(rows) - maxList
		}
		if start < 0 {
			start = 0
		}
	}
	end := minInt(start+maxList, len(rows))

	rowBudget := maxInt(width-2, 10)
	labelW := minInt(26, rowBudget/2)
	valW := maxInt(rowBudget-labelW-2, 8)

	for i := start; i < end; i++ {
		r := rows[i]
		focused := i == cursor
		prefix := m.theme.RenderFocusPrefix(focused)
		left := padRightWidth(r.label, labelW)
		right := truncateWidth(r.value, valW)
		if focused {
			body = append(body, prefix+m.theme.Bold.Render(left)+"  "+m.theme.Accent.Render(right))
		} else {
			body = append(body, prefix+m.theme.Primary.Render(left)+"  "+m.theme.Dim.Render(right))
		}
	}

	body = append(body, m.theme.RenderDivider(width))
	body = append(body, m.theme.Dim.Render(truncateWidth(rows[cursor].help, width)))

	if m.settingsErr != "" {
		body = append(body, m.theme.Bold.Render(truncateWidth("Error: "+m.settingsErr, width)))
	} else if m.settingsMsg != "" {
		body = append(body, m.theme.Accent.Render(truncateWidth(m.settingsMsg, width)))
	}

	footer := m.theme.RenderKeyHints(width, "Up/Down", "move", "Enter/Space", "change", "Esc", "back")
	return composeScreen(header, body, footer, height)
}
