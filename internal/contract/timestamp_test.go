package contract

import (
	"encoding/json"
	"testing"
	"time"
)

func TestTimestampMarshal(t *testing.T) {
	amsterdam := time.FixedZone("CET", 3600)
	tests := []struct {
		name string
		in   time.Time
		want string
	}{
		{"keeps trailing zeros", time.Date(2026, 12, 7, 10, 41, 3, 120e6, time.UTC), `"2026-12-07T10:41:03.120Z"`},
		{"whole second", time.Date(2026, 12, 7, 10, 41, 3, 0, time.UTC), `"2026-12-07T10:41:03.000Z"`},
		{"truncates below a millisecond", time.Date(2026, 12, 7, 10, 41, 3, 120_999_999, time.UTC), `"2026-12-07T10:41:03.120Z"`},
		{"converts to UTC", time.Date(2026, 12, 7, 11, 41, 3, 0, amsterdam), `"2026-12-07T10:41:03.000Z"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(NewTimestamp(tt.in))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Fatalf("got %s, want %s", got, tt.want)
			}
		})
	}
}

func TestTimestampUnmarshal(t *testing.T) {
	tests := []struct {
		in      string
		want    time.Time
		wantErr bool
	}{
		{in: `"2026-12-07T10:41:03.120Z"`, want: time.Date(2026, 12, 7, 10, 41, 3, 120e6, time.UTC)},
		{in: `"2026-12-07T10:41:03Z"`, want: time.Date(2026, 12, 7, 10, 41, 3, 0, time.UTC)},
		{in: `"2026-12-07T11:41:03.5+01:00"`, want: time.Date(2026, 12, 7, 10, 41, 3, 500e6, time.UTC)},
		{in: `"2026-12-07T10:41:03.1205Z"`, want: time.Date(2026, 12, 7, 10, 41, 3, 120e6, time.UTC)},
		{in: `"yesterday"`, wantErr: true},
		{in: `1765104063`, wantErr: true},
		{in: `""`, wantErr: true},
		{in: `"`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			var ts Timestamp
			err := json.Unmarshal([]byte(tt.in), &ts)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("got %v, want an error", ts)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !ts.Equal(tt.want) || ts.Location() != time.UTC {
				t.Fatalf("got %v, want %v in UTC", ts.Time, tt.want)
			}
		})
	}
}

func TestTimestampMarshalRejectsYearsOutsideRFC3339(t *testing.T) {
	for _, year := range []int{-1, 10000} {
		if _, err := json.Marshal(NewTimestamp(time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC))); err == nil {
			t.Errorf("year %d: want an error", year)
		}
	}
}

func TestNewTimestampNormalises(t *testing.T) {
	in := time.Date(2026, 12, 7, 11, 41, 3, 120_999_999, time.FixedZone("CET", 3600))
	got := NewTimestamp(in)
	if want := time.Date(2026, 12, 7, 10, 41, 3, 120e6, time.UTC); !got.Equal(want) || got.Location() != time.UTC {
		t.Fatalf("got %v, want %v in UTC", got.Time, want)
	}
}
