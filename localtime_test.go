package toml_test

import (
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/internal/assert"
)

func TestLocalDate_AsTime(t *testing.T) {
	d := toml.LocalDate{2021, 6, 8}
	cast := d.AsTime(time.UTC)
	assert.Equal(t, time.Date(2021, time.June, 8, 0, 0, 0, 0, time.UTC), cast)
}

func TestLocalDate_String(t *testing.T) {
	d := toml.LocalDate{2021, 6, 8}
	assert.Equal(t, "2021-06-08", d.String())
}

func TestLocalDate_MarshalText(t *testing.T) {
	d := toml.LocalDate{2021, 6, 8}
	b, err := d.MarshalText()
	assert.NoError(t, err)
	assert.Equal(t, []byte("2021-06-08"), b)
}

func TestLocalDate_MarshalText_Invalid(t *testing.T) {
	// MarshalText is an encoding boundary: values the decoder would reject
	// must return an error instead of being emitted (the zero value used to
	// produce "0000-00-00", which UnmarshalText refuses as an impossible
	// date).
	examples := []struct {
		desc     string
		d        toml.LocalDate
		contains string
	}{
		{"zero value", toml.LocalDate{}, "month 0"},
		{"month 13", toml.LocalDate{Year: 2024, Month: 13, Day: 5}, "month 13"},
		{"day 0", toml.LocalDate{Year: 2024, Month: 2, Day: 0}, "day out of range"},
		{"february 30", toml.LocalDate{Year: 2023, Month: 2, Day: 30}, "day out of range"},
		{"year negative", toml.LocalDate{Year: -1, Month: 1, Day: 1}, "year -1"},
		{"year 10000", toml.LocalDate{Year: 10000, Month: 1, Day: 1}, "year 10000"},
	}
	for _, e := range examples {
		t.Run(e.desc, func(t *testing.T) {
			b, err := e.d.MarshalText()
			assert.Error(t, err, "expected MarshalText to reject %s, got %q", e.desc, string(b))
			assert.True(t, strings.Contains(err.Error(), e.contains), "error %q should mention %q", err, e.contains)
		})
	}
}

func TestLocalDate_UnmarshalMarshalText(t *testing.T) {
	d := toml.LocalDate{}
	err := d.UnmarshalText([]byte("2021-06-08"))
	assert.NoError(t, err)
	assert.Equal(t, toml.LocalDate{2021, 6, 8}, d)

	err = d.UnmarshalText([]byte("what"))
	assert.Error(t, err)
}

func TestLocalTime_String(t *testing.T) {
	d := toml.LocalTime{20, 12, 1, 2, 9}
	assert.Equal(t, "20:12:01.000000002", d.String())
	d = toml.LocalTime{20, 12, 1, 0, 0}
	assert.Equal(t, "20:12:01", d.String())
	d = toml.LocalTime{20, 12, 1, 0, 9}
	assert.Equal(t, "20:12:01.000000000", d.String())
	d = toml.LocalTime{20, 12, 1, 100, 0}
	assert.Equal(t, "20:12:01.0000001", d.String())
}

func TestLocalTime_MarshalText(t *testing.T) {
	d := toml.LocalTime{20, 12, 1, 2, 9}
	b, err := d.MarshalText()
	assert.NoError(t, err)
	assert.Equal(t, []byte("20:12:01.000000002"), b)
}

func TestLocalTime_MarshalText_Invalid(t *testing.T) {
	// A Precision above 9 used to panic inside String(); MarshalText must
	// return an error instead. The other out-of-range components are
	// rejected for the same reason as in LocalDate above.
	examples := []struct {
		desc     string
		d        toml.LocalTime
		contains string
	}{
		{"hour 24", toml.LocalTime{Hour: 24}, "hour 24"},
		{"minute 60", toml.LocalTime{Minute: 60}, "minute 60"},
		{"second 60", toml.LocalTime{Second: 60}, "second 60"},
		{"nanosecond negative", toml.LocalTime{Nanosecond: -1}, "nanosecond -1"},
		{"nanosecond 1e9", toml.LocalTime{Nanosecond: 1000000000}, "nanosecond 1000000000"},
		{"precision above 9", toml.LocalTime{Hour: 1, Minute: 2, Second: 3, Precision: 10}, "precision 10"},
	}
	for _, e := range examples {
		t.Run(e.desc, func(t *testing.T) {
			b, err := e.d.MarshalText()
			assert.Error(t, err, "expected MarshalText to reject %s, got %q", e.desc, string(b))
			assert.True(t, strings.Contains(err.Error(), e.contains), "error %q should mention %q", err, e.contains)
		})
	}
}

func TestLocalTime_UnmarshalMarshalText(t *testing.T) {
	d := toml.LocalTime{}
	err := d.UnmarshalText([]byte("20:12:01.000000002"))
	assert.NoError(t, err)
	assert.Equal(t, toml.LocalTime{20, 12, 1, 2, 9}, d)

	err = d.UnmarshalText([]byte("what"))
	assert.Error(t, err)

	err = d.UnmarshalText([]byte("20:12:01.000000002 bad"))
	assert.Error(t, err)
}

func TestLocalTime_UnmarshalText_WithoutSeconds(t *testing.T) {
	d := toml.LocalTime{}
	err := d.UnmarshalText([]byte("14:15"))
	assert.NoError(t, err)
	assert.Equal(t, toml.LocalTime{14, 15, 0, 0, 0}, d)
}

func TestLocalTime_RoundTrip(t *testing.T) {
	var d struct{ A toml.LocalTime }
	err := toml.Unmarshal([]byte("a=20:12:01.500"), &d)
	assert.NoError(t, err)
	assert.Equal(t, "20:12:01.500", d.A.String())
}

func TestLocalDateTime_AsTime(t *testing.T) {
	d := toml.LocalDateTime{
		toml.LocalDate{2021, 6, 8},
		toml.LocalTime{20, 12, 1, 2, 9},
	}
	cast := d.AsTime(time.UTC)
	assert.Equal(t, time.Date(2021, time.June, 8, 20, 12, 1, 2, time.UTC), cast)
}

func TestLocalDateTime_String(t *testing.T) {
	d := toml.LocalDateTime{
		toml.LocalDate{2021, 6, 8},
		toml.LocalTime{20, 12, 1, 2, 9},
	}
	assert.Equal(t, "2021-06-08T20:12:01.000000002", d.String())
}

func TestLocalDateTime_MarshalText(t *testing.T) {
	d := toml.LocalDateTime{
		toml.LocalDate{2021, 6, 8},
		toml.LocalTime{20, 12, 1, 2, 9},
	}
	b, err := d.MarshalText()
	assert.NoError(t, err)
	assert.Equal(t, []byte("2021-06-08T20:12:01.000000002"), b)
}

func TestLocalDateTime_MarshalText_Invalid(t *testing.T) {
	examples := []struct {
		desc     string
		d        toml.LocalDateTime
		contains string
	}{
		{
			"zero value",
			toml.LocalDateTime{},
			"month 0",
		},
		{
			"invalid time",
			toml.LocalDateTime{
				LocalDate: toml.LocalDate{Year: 2021, Month: 6, Day: 8},
				LocalTime: toml.LocalTime{Hour: 1, Minute: 2, Second: 3, Precision: 10},
			},
			"precision 10",
		},
	}
	for _, e := range examples {
		t.Run(e.desc, func(t *testing.T) {
			b, err := e.d.MarshalText()
			assert.Error(t, err, "expected MarshalText to reject %s, got %q", e.desc, string(b))
			assert.True(t, strings.Contains(err.Error(), e.contains), "error %q should mention %q", err, e.contains)
		})
	}
}

func TestLocalDateTime_UnmarshalMarshalText(t *testing.T) {
	d := toml.LocalDateTime{}
	err := d.UnmarshalText([]byte("2021-06-08 20:12:01.000000002"))
	assert.NoError(t, err)
	assert.Equal(t, toml.LocalDateTime{
		toml.LocalDate{2021, 6, 8},
		toml.LocalTime{20, 12, 1, 2, 9},
	}, d)

	err = d.UnmarshalText([]byte("what"))
	assert.Error(t, err)

	err = d.UnmarshalText([]byte("2021-06-08 20:12:01.000000002 bad"))
	assert.Error(t, err)
}
