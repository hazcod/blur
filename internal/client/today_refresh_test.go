package client

import "testing"

// A suggestion the note worker saves is announced as a note-processing change.
// The quick panel's day preview lists suggestions too, so it reloads on that
// signal just as the Today page does.
func TestDayReloadsWhereverItIsShown(t *testing.T) {
	for _, tc := range []struct {
		name    string
		desktop *desktop
		want    bool
	}{
		{"Today page", &desktop{page: "Today", todayLoading: true}, true},
		{"quick panel day preview", &desktop{page: "Ask", quickPreview: true, todayLoading: true}, true},
		{"neither", &desktop{page: "Ask", todayLoading: true}, false},
	} {
		d := tc.desktop
		d.refreshTodayIfShown()
		if d.todayRefreshPending != tc.want {
			t.Errorf("%s: reload asked for = %v, want %v", tc.name, d.todayRefreshPending, tc.want)
		}
	}
}
