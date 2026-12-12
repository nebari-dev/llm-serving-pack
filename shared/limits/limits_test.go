package limits

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

func amt(t *testing.T, s string) *Amount {
	t.Helper()
	a, err := ParseAmount(s)
	if err != nil {
		t.Fatalf("ParseAmount(%q): %v", s, err)
	}
	return &a
}

func TestParseAmount(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "0", want: "0"},
		{in: "0.00", want: "0"},
		{in: "10", want: "10"},
		{in: "10.50", want: "10.5"},
		{in: "0.000001", want: "0.000001"},
		{in: "-1", wantErr: true},
		{in: "1e3", wantErr: true},
		{in: "", wantErr: true},
		{in: " 5", wantErr: true},
		{in: "5 ", wantErr: true},
		{in: "abc", wantErr: true},
		{in: "+5", wantErr: true},
		{in: "5.", wantErr: true},
		{in: ".5", wantErr: true},
		{in: "1/2", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseAmount(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseAmount(%q) = %s, want error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseAmount(%q): %v", tt.in, err)
			}
			if got.String() != tt.want {
				t.Fatalf("String() = %q, want %q", got.String(), tt.want)
			}
		})
	}
}

func TestAmountCmpAdd(t *testing.T) {
	var zero Amount
	tests := []struct {
		name string
		a, b Amount
		want int
	}{
		{"less", *amt(t, "1"), *amt(t, "2"), -1},
		{"equal across scale", *amt(t, "10.00"), *amt(t, "10"), 0},
		{"greater", *amt(t, "10.01"), *amt(t, "10"), 1},
		{"zero value is zero", zero, *amt(t, "0"), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.a.Cmp(tt.b); got != tt.want {
				t.Fatalf("Cmp = %d, want %d", got, tt.want)
			}
		})
	}
	if got := amt(t, "0.1").Add(*amt(t, "0.2")); got.String() != "0.3" {
		t.Fatalf("0.1+0.2 = %s, want 0.3", got)
	}
	if zero.String() != "0" {
		t.Fatalf("zero String = %q", zero.String())
	}
}

func TestOver(t *testing.T) {
	tests := []struct {
		name  string
		spent string
		limit *Amount
		want  bool
	}{
		{"nil limit never over", "1000", nil, false},
		{"limit zero spent zero is over", "0", amt(t, "0"), true},
		{"spent equal to limit is over", "10.00", amt(t, "10"), true},
		{"below", "9.99", amt(t, "10"), false},
		{"above", "10.01", amt(t, "10"), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Over(*amt(t, tt.spent), tt.limit); got != tt.want {
				t.Fatalf("Over = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEffective(t *testing.T) {
	set := Set{
		Default: &Entry{Kind: KindDefault, Limit: amt(t, "5")},
		Groups: map[string]Entry{
			"/org/team-a":   {Kind: KindGroup, Key: "/org/team-a", Limit: amt(t, "20")},
			"/org/team-b":   {Kind: KindGroup, Key: "/org/team-b", Limit: amt(t, "50")},
			"/org/team-a-b": {Kind: KindGroup, Key: "/org/team-a-b", Limit: amt(t, "999")},
			"/org/free":     {Kind: KindGroup, Key: "/org/free", Limit: nil},
		},
		People: map[string]Entry{
			"alice": {Kind: KindPerson, Key: "alice", Limit: amt(t, "1")},
			"bob":   {Kind: KindPerson, Key: "bob", Limit: nil},
			"zero":  {Kind: KindPerson, Key: "zero", Limit: amt(t, "0")},
		},
	}
	tests := []struct {
		name    string
		set     Set
		subject string
		groups  []string
		form    oidc.GroupForm
		source  string
		key     string
		limit   string // "" means nil
	}{
		{"person wins over group", set, "alice", []string{"/org/team-b"}, oidc.GroupFormPath, "person", "alice", "1"},
		{"person no limit wins over group", set, "bob", []string{"/org/team-a"}, oidc.GroupFormPath, "person", "bob", ""},
		{"person zero limit", set, "zero", []string{"/org/team-b"}, oidc.GroupFormPath, "person", "zero", "0"},
		{"highest group", set, "carol", []string{"/org/team-a", "/org/team-b"}, oidc.GroupFormPath, "group", "/org/team-b", "50"},
		{"no limit group beats any amount", set, "carol", []string{"/org/team-b", "/org/free"}, oidc.GroupFormPath, "group", "/org/free", ""},
		{"default when no group matches", set, "carol", []string{"/org/other"}, oidc.GroupFormPath, "default", "", "5"},
		{"default when no groups", set, "carol", nil, oidc.GroupFormPath, "default", "", "5"},
		{"none", Set{}, "carol", []string{"/org/team-a"}, oidc.GroupFormPath, "none", "", ""},
		{"default no limit entry", Set{Default: &Entry{Kind: KindDefault}}, "carol", nil, oidc.GroupFormPath, "default", "", ""},
		{"empty subject skips people", set, "", nil, oidc.GroupFormPath, "default", "", "5"},
		{"path form: token without leading slash matches", set, "carol", []string{"org/team-a"}, oidc.GroupFormPath, "group", "/org/team-a", "20"},
		{"path form: prefix of name does not match", set, "carol", []string{"/org/team"}, oidc.GroupFormPath, "default", "", "5"},
		{"path form: team-a never matches team-a-b", Set{Groups: map[string]Entry{"/org/team-a-b": {Kind: KindGroup, Key: "/org/team-a-b", Limit: amt(t, "9")}}}, "carol", []string{"/org/team-a"}, oidc.GroupFormPath, "none", "", ""},
		{"path form: stored without slash matches token with slash", Set{Groups: map[string]Entry{"org/team-a": {Kind: KindGroup, Key: "org/team-a", Limit: amt(t, "7")}}}, "carol", []string{"/org/team-a"}, oidc.GroupFormPath, "group", "org/team-a", "7"},
		{"name form: exact", Set{Groups: map[string]Entry{"team-a": {Kind: KindGroup, Key: "team-a", Limit: amt(t, "7")}}}, "carol", []string{" team-a "}, oidc.GroupFormName, "group", "team-a", "7"},
		{"name form: path value does not match bare name", Set{Groups: map[string]Entry{"team-a": {Kind: KindGroup, Key: "team-a", Limit: amt(t, "7")}}}, "carol", []string{"/org/team-a"}, oidc.GroupFormName, "none", "", ""},
		{"name form: team-a never matches team-a-b", Set{Groups: map[string]Entry{"team-a-b": {Kind: KindGroup, Key: "team-a-b", Limit: amt(t, "7")}}}, "carol", []string{"team-a"}, oidc.GroupFormName, "none", "", ""},
		{"empty token group matches nothing", Set{Groups: map[string]Entry{"/": {Kind: KindGroup, Key: "/", Limit: amt(t, "7")}}}, "carol", []string{"", "/"}, oidc.GroupFormPath, "none", "", ""},
		{"tie picks the smaller key", Set{Groups: map[string]Entry{
			"/b": {Kind: KindGroup, Key: "/b", Limit: amt(t, "3")},
			"/a": {Kind: KindGroup, Key: "/a", Limit: amt(t, "3")},
		}}, "carol", []string{"/b", "/a"}, oidc.GroupFormPath, "group", "/a", "3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.set.Effective(tt.subject, tt.groups, tt.form)
			if got.Source != tt.source || got.Key != tt.key {
				t.Fatalf("source/key = %q/%q, want %q/%q", got.Source, got.Key, tt.source, tt.key)
			}
			if tt.limit == "" {
				if got.Limit != nil {
					t.Fatalf("limit = %s, want nil", got.Limit)
				}
				return
			}
			if got.Limit == nil || got.Limit.String() != tt.limit {
				t.Fatalf("limit = %v, want %s", got.Limit, tt.limit)
			}
		})
	}
}

func TestPeriod(t *testing.T) {
	est := time.FixedZone("EST", -5*3600)
	tests := []struct {
		name       string
		now        time.Time
		start, end time.Time
	}{
		{"last second of year", time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC),
			time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"first instant of year", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)},
		{"non-UTC input is read in UTC", time.Date(2026, 12, 31, 20, 0, 0, 0, est), // 2027-01-01T01:00Z
			time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)},
		{"february", time.Date(2027, 2, 15, 12, 0, 0, 0, time.UTC),
			time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, e := Period(tt.now)
			if !s.Equal(tt.start) || !e.Equal(tt.end) || s.Location() != time.UTC || e.Location() != time.UTC {
				t.Fatalf("Period = %v, %v; want %v, %v", s, e, tt.start, tt.end)
			}
		})
	}
}

func TestSetJSON(t *testing.T) {
	in := Set{
		Default: &Entry{Kind: KindDefault, Limit: amt(t, "5")},
		Groups:  map[string]Entry{"/org/a": {Kind: KindGroup, Key: "/org/a", Limit: nil}},
		People:  map[string]Entry{"s1": {Kind: KindPerson, Key: "s1", Name: "alice", Limit: amt(t, "10.50")}},
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"default":{"kind":"default","key":"","limit":"5"},"groups":{"/org/a":{"kind":"group","key":"/org/a","limit":null}},"people":{"s1":{"kind":"person","key":"s1","name":"alice","limit":"10.5"}}}`
	if string(b) != want {
		t.Fatalf("json = %s\nwant   %s", b, want)
	}
	var out Set
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Groups["/org/a"].Limit != nil {
		t.Fatalf("null limit round-tripped to %v", out.Groups["/org/a"].Limit)
	}
	if out.People["s1"].Limit.String() != "10.5" || out.People["s1"].Name != "alice" || out.Default.Limit.String() != "5" {
		t.Fatalf("round trip mismatch: %+v", out)
	}
}

func TestAmountUnmarshalRejects(t *testing.T) {
	for _, in := range []string{`10`, `-1`, `"-1"`, `"1e3"`, `""`, `true`, `{}`} {
		t.Run(in, func(t *testing.T) {
			var e Entry
			if err := json.Unmarshal([]byte(`{"kind":"person","key":"x","limit":`+in+`}`), &e); err == nil {
				t.Fatalf("limit %s accepted as %v", in, e.Limit)
			}
		})
	}
}
