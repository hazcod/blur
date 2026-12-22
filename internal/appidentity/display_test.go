package appidentity

import "testing"

func TestAppDisplayNameStaysReadableForUnlistedIdentifiers(t *testing.T) {
	for id, want := range map[string]string{
		"org.example.reader":   "Reader",
		"notepad.exe":          "Notepad",
		"Code.EXE":             "Code",
		"org.telegram.desktop": "Telegram",
	} {
		if got := AppDisplayName(id); got != want {
			t.Errorf("AppDisplayName(%q) = %q, want %q", id, got, want)
		}
	}
}
