package appidentity

import "strings"

// AppDisplayName is the name a person knows an app by, for labels in answers and
// activity views.
func AppDisplayName(appID string) string {
	if strings.TrimSpace(appID) == "" || strings.HasSuffix(appID, ".") {
		return "Unknown app"
	}
	switch strings.ToLower(appID) {
	case "com.tinyspeck.slackmacgap", "com.slack":
		return "Slack"
	case "com.apple.safari":
		return "Safari"
	case "com.kagi.kagimacos":
		return "Orion"
	case "com.google.chrome":
		return "Chrome"
	case "com.microsoft.vscode":
		return "Visual Studio Code"
	case "com.apple.finder":
		return "Finder"
	case "com.apple.mail":
		return "Mail"
	case "com.apple.notes":
		return "Notes"
	case "com.apple.terminal":
		return "Terminal"
	case "net.whatsapp.whatsapp":
		return "WhatsApp"
	case "notion.id":
		return "Notion"
	case "com.microsoft.teams2":
		return "Teams"
	case "us.zoom.xos":
		return "Zoom"
	case "com.apple.mobilesms":
		return "Messages"
	case "com.apple.ical":
		return "Calendar"
	case "company.thebrowser.browser":
		return "Arc"
	case "org.mozilla.firefox":
		return "Firefox"
	}
	// Windows identifies an app by its executable, and some Linux identifiers
	// end in ".desktop"; neither suffix says which app it is.
	for _, suffix := range []string{".exe", ".desktop"} {
		if cut := len(appID) - len(suffix); cut > 0 && strings.EqualFold(appID[cut:], suffix) {
			appID = appID[:cut]
		}
	}
	if index := strings.LastIndexByte(appID, '.'); index >= 0 && index+1 < len(appID) {
		appID = appID[index+1:]
	}
	return strings.ToUpper(appID[:1]) + appID[1:]
}
