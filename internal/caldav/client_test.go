package caldav

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-ical"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListEventsEndTimes(t *testing.T) {
	start := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		dtend    string
		duration string
		wantEnd  time.Time
	}{
		{
			name:    "explicit end",
			dtend:   "20260115T110000Z",
			wantEnd: start.Add(time.Hour),
		},
		{
			name:     "duration without explicit end",
			duration: "PT2H",
			wantEnd:  start.Add(2 * time.Hour),
		},
		{
			name:     "explicit end takes precedence over duration",
			dtend:    "20260115T110000Z",
			duration: "PT2H",
			wantEnd:  start.Add(time.Hour),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "REPORT", r.Method)
				assert.Equal(t, "/calendar/", r.URL.Path)
				var query struct {
					Components []struct {
						Name  string `xml:"name,attr"`
						Props []struct {
							Name string `xml:"name,attr"`
						} `xml:"prop"`
					} `xml:"prop>calendar-data>comp>comp"`
				}
				if err := xml.NewDecoder(r.Body).Decode(&query); !assert.NoError(t, err) {
					http.Error(w, "invalid calendar query", http.StatusBadRequest)
					return
				}
				requested := make(map[string]bool)
				for _, comp := range query.Components {
					if comp.Name == "VEVENT" {
						for _, prop := range comp.Props {
							requested[prop.Name] = true
						}
					}
				}
				assert.True(t, requested["DTEND"], "query must request DTEND")
				assert.True(t, requested["DURATION"], "query must request DURATION")

				// Like a CalDAV server, return only the requested time properties.
				var times strings.Builder
				if requested["DTEND"] && tt.dtend != "" {
					fmt.Fprintf(&times, "DTEND:%s\r\n", tt.dtend)
				}
				if requested["DURATION"] && tt.duration != "" {
					fmt.Fprintf(&times, "DURATION:%s\r\n", tt.duration)
				}
				w.Header().Set("Content-Type", "application/xml; charset=utf-8")
				w.WriteHeader(http.StatusMultiStatus)
				fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">
<d:response><d:href>/calendar/event.ics</d:href><d:propstat><d:prop>
<d:getetag>"test-etag"</d:getetag><c:calendar-data><![CDATA[BEGIN:VCALENDAR
VERSION:2.0
BEGIN:VEVENT
UID:test-event@example.com
SUMMARY:Test event
DTSTART:20260115T100000Z
%sEND:VEVENT
END:VCALENDAR
]]></c:calendar-data></d:prop><d:status>HTTP/1.1 200 OK</d:status>
</d:propstat></d:response></d:multistatus>`, times.String())
			}))
			defer server.Close()

			client, err := Connect(Config{URL: server.URL})
			require.NoError(t, err)
			defer client.Close()
			events, err := client.ListEvents(context.Background(), "/calendar/", start, start.Add(24*time.Hour))
			require.NoError(t, err)
			require.Len(t, events, 1)
			assert.Equal(t, start, events[0].Start)
			assert.Equal(t, tt.wantEnd, events[0].End)
		})
	}
}

func TestListEventsRequestsAndReadsExpandedOccurrences(t *testing.T) {
	start := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "REPORT", r.Method)
		assert.Equal(t, "/calendar/", r.URL.Path)
		var query struct {
			Expand *struct {
				Start string `xml:"start,attr"`
				End   string `xml:"end,attr"`
			} `xml:"prop>calendar-data>expand"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&query); !assert.NoError(t, err) {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		assert.NotNil(t, query.Expand, "range queries must request server-side recurrence expansion")
		if query.Expand != nil {
			assert.Equal(t, "20260115T000000Z", query.Expand.Start)
			assert.Equal(t, "20260117T000000Z", query.Expand.End)
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		// A CalDAV server returns multiple VEVENT components for an expanded
		// resource, including moved and cancelled exceptions with the same UID.
		fmt.Fprint(w, `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">
<d:response><d:href>/calendar/series.ics</d:href><d:propstat><d:prop>
<d:getetag>"series-etag"</d:getetag><c:calendar-data><![CDATA[BEGIN:VCALENDAR
VERSION:2.0
BEGIN:VEVENT
UID:weekly@example.invalid
RECURRENCE-ID:20260115T100000Z
SUMMARY:Normal occurrence
DTSTART:20260115T100000Z
DURATION:PT1H
STATUS:CONFIRMED
END:VEVENT
BEGIN:VEVENT
UID:weekly@example.invalid
RECURRENCE-ID:20260116T100000Z
SUMMARY:Moved occurrence
DTSTART:20260116T120000Z
DTEND:20260116T133000Z
STATUS:TENTATIVE
END:VEVENT
BEGIN:VEVENT
UID:weekly@example.invalid
RECURRENCE-ID:20260116T150000Z
SUMMARY:Cancelled occurrence
DTSTART:20260116T150000Z
DURATION:PT30M
STATUS:CANCELLED
END:VEVENT
END:VCALENDAR
]]></c:calendar-data></d:prop><d:status>HTTP/1.1 200 OK</d:status>
</d:propstat></d:response>
<d:response><d:href>/calendar/all-day.ics</d:href><d:propstat><d:prop>
<d:getetag>"all-day-etag"</d:getetag><c:calendar-data><![CDATA[BEGIN:VCALENDAR
VERSION:2.0
BEGIN:VEVENT
UID:all-day@example.invalid
RECURRENCE-ID;VALUE=DATE:20260116
SUMMARY:All-day occurrence
DTSTART;VALUE=DATE:20260116
DTEND;VALUE=DATE:20260117
END:VEVENT
END:VCALENDAR
]]></c:calendar-data></d:prop><d:status>HTTP/1.1 200 OK</d:status>
</d:propstat></d:response></d:multistatus>`)
	}))
	defer server.Close()
	client, err := Connect(Config{URL: server.URL})
	require.NoError(t, err)
	defer client.Close()
	events, err := client.ListEvents(context.Background(), "/calendar/", start, end)
	require.NoError(t, err)
	require.Len(t, events, 4, "all expanded occurrences must survive parsing")
	require.Equal(t, start.Add(10*time.Hour), events[0].Start)
	require.Equal(t, start.Add(11*time.Hour), events[0].End)
	require.Equal(t, start.AddDate(0, 0, 1).Add(12*time.Hour), events[1].Start)
	require.Equal(t, start.AddDate(0, 0, 1).Add(13*time.Hour+30*time.Minute), events[1].End)
	require.Equal(t, "TENTATIVE", events[1].Status)
	require.Equal(t, "CANCELLED", events[2].Status)
	require.Equal(t, 30*time.Minute, events[2].End.Sub(events[2].Start))
	require.True(t, events[3].AllDay)
	require.Equal(t, "2026-01-16", events[3].Start.Format("2006-01-02"))
	require.Equal(t, "2026-01-17", events[3].End.Format("2006-01-02"))
	for _, event := range events[:3] {
		require.Equal(t, "weekly@example.invalid", event.UID)
		require.Equal(t, "series-etag", event.ETag)
	}
	require.Equal(t, "all-day@example.invalid", events[3].UID)
	require.Equal(t, "all-day-etag", events[3].ETag)
}

func TestListEventsExpansionFailureIsNotEmptyCalendar(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "synthetic expansion refusal", http.StatusForbidden)
	}))
	defer server.Close()
	client, err := Connect(Config{URL: server.URL})
	require.NoError(t, err)
	defer client.Close()
	start := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	events, err := client.ListEvents(context.Background(), "/calendar/", start, start.AddDate(0, 0, 1))
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to query calendar")
	require.Nil(t, events)
}

func TestParseICalEvent(t *testing.T) {
	tests := []struct {
		name     string
		icalData string
		want     *Event
		wantErr  bool
	}{
		{
			name: "simple event",
			icalData: `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Test//Test//EN
BEGIN:VEVENT
UID:test-123@example.com
SUMMARY:Team Meeting
DESCRIPTION:Weekly sync
LOCATION:Conference Room A
DTSTART:20260115T100000Z
DTEND:20260115T110000Z
STATUS:CONFIRMED
END:VEVENT
END:VCALENDAR`,
			want: &Event{
				UID:         "test-123@example.com",
				Summary:     "Team Meeting",
				Description: "Weekly sync",
				Location:    "Conference Room A",
				Status:      "CONFIRMED",
				AllDay:      false,
			},
			wantErr: false,
		},
		{
			name: "all-day event",
			icalData: `BEGIN:VCALENDAR
VERSION:2.0
BEGIN:VEVENT
UID:allday-456@example.com
SUMMARY:Holiday
DTSTART;VALUE=DATE:20260125
DTEND;VALUE=DATE:20260126
END:VEVENT
END:VCALENDAR`,
			want: &Event{
				UID:     "allday-456@example.com",
				Summary: "Holiday",
				AllDay:  true,
			},
			wantErr: false,
		},
		{
			name: "event with attendees",
			icalData: `BEGIN:VCALENDAR
VERSION:2.0
BEGIN:VEVENT
UID:meeting-789@example.com
SUMMARY:Review
ORGANIZER:mailto:boss@example.com
ATTENDEE:mailto:alice@example.com
ATTENDEE:mailto:bob@example.com
DTSTART:20260120T140000Z
DTEND:20260120T150000Z
END:VEVENT
END:VCALENDAR`,
			want: &Event{
				UID:       "meeting-789@example.com",
				Summary:   "Review",
				Organizer: "boss@example.com",
				Attendees: []string{"alice@example.com", "bob@example.com"},
				AllDay:    false,
			},
			wantErr: false,
		},
		{
			name: "empty calendar",
			icalData: `BEGIN:VCALENDAR
VERSION:2.0
END:VCALENDAR`,
			want:    nil,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cal, err := ical.NewDecoder(strings.NewReader(tt.icalData)).Decode()
			require.NoError(t, err)

			got, err := parseICalEvent(cal)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)

			assert.Equal(t, tt.want.UID, got.UID)
			assert.Equal(t, tt.want.Summary, got.Summary)
			assert.Equal(t, tt.want.Description, got.Description)
			assert.Equal(t, tt.want.Location, got.Location)
			assert.Equal(t, tt.want.Status, got.Status)
			assert.Equal(t, tt.want.AllDay, got.AllDay)
			assert.Equal(t, tt.want.Organizer, got.Organizer)
			assert.Equal(t, tt.want.Attendees, got.Attendees)
		})
	}
}

func TestParseICalEvent_NilCalendar(t *testing.T) {
	_, err := parseICalEvent(nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "nil calendar")
}

func TestCreateICalEvent(t *testing.T) {
	tests := []struct {
		name  string
		event *Event
	}{
		{
			name: "simple event",
			event: &Event{
				UID:         "create-test-1@sog",
				Summary:     "Test Event",
				Description: "A test event",
				Location:    "Test Location",
				Start:       time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC),
				End:         time.Date(2026, 1, 15, 11, 0, 0, 0, time.UTC),
				AllDay:      false,
			},
		},
		{
			name: "all-day event",
			event: &Event{
				UID:     "create-test-2@sog",
				Summary: "All Day Event",
				Start:   time.Date(2026, 1, 20, 0, 0, 0, 0, time.UTC),
				End:     time.Date(2026, 1, 21, 0, 0, 0, 0, time.UTC),
				AllDay:  true,
			},
		},
		{
			name: "event with attendees",
			event: &Event{
				UID:       "create-test-3@sog",
				Summary:   "Meeting",
				Start:     time.Date(2026, 1, 18, 14, 0, 0, 0, time.UTC),
				End:       time.Date(2026, 1, 18, 15, 0, 0, 0, time.UTC),
				Organizer: "organizer@example.com",
				Attendees: []string{"a@example.com", "b@example.com"},
				Status:    "CONFIRMED",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cal := createICalEvent(tt.event)
			require.NotNil(t, cal)

			// Verify it round-trips
			parsed, err := parseICalEvent(cal)
			require.NoError(t, err)

			assert.Equal(t, tt.event.UID, parsed.UID)
			assert.Equal(t, tt.event.Summary, parsed.Summary)
			assert.Equal(t, tt.event.Description, parsed.Description)
			assert.Equal(t, tt.event.Location, parsed.Location)
			assert.Equal(t, tt.event.AllDay, parsed.AllDay)
			assert.Equal(t, tt.event.Organizer, parsed.Organizer)
			assert.Equal(t, tt.event.Attendees, parsed.Attendees)
		})
	}
}

func TestAddEmailReminder(t *testing.T) {
	start := time.Date(2026, 11, 30, 22, 45, 0, 0, time.UTC)
	event := &Event{UID: "reminder", Summary: "Test, reminder", Start: start, End: start.Add(time.Hour)}
	client := &Client{email: "test@example.com"}
	if err := client.AddEmailReminder(event, 0); err == nil || len(event.Reminders()) != 0 {
		t.Fatal("nonpositive reminder must not be added")
	}
	if err := client.AddEmailReminder(event, 5); err != nil {
		t.Fatal(err)
	}
	var wire strings.Builder
	if err := ical.NewEncoder(&wire).Encode(createICalEvent(event)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"TRIGGER:-PT5M", "ACTION:EMAIL", "ATTENDEE:mailto:test@example.com"} {
		if !strings.Contains(wire.String(), want) {
			t.Fatalf("serialized alarm missing %q", want)
		}
	}
	cal, err := ical.NewDecoder(strings.NewReader(wire.String())).Decode()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := parseICalEvent(cal)
	if err != nil {
		t.Fatal(err)
	}
	if rs := decoded.Reminders(); len(rs) != 1 || rs[0] != (Reminder{Action: "EMAIL", Trigger: "-PT5M"}) || len(decoded.Attendees) != 0 {
		t.Fatalf("expected an email alarm but no event invitation; got %+v, attendees %v", rs, decoded.Attendees)
	}
}

func TestEventEditPreservesAlarms(t *testing.T) {
	start := time.Date(2026, 11, 30, 22, 45, 0, 0, time.UTC)
	original := createICalEvent(&Event{UID: "reminder", Summary: "Before", Start: start, End: start.Add(time.Hour)})
	email := ical.NewComponent(ical.CompAlarm)
	email.Props.SetText("ACTION", "EMAIL")
	email.Props.SetText("TRIGGER", "-PT15M")
	email.Props.SetText("ATTENDEE", "mailto:example@example.com")
	display := ical.NewComponent(ical.CompAlarm)
	display.Props.SetText("ACTION", "DISPLAY")
	display.Props.SetText("TRIGGER", "-PT5M")
	original.Children[0].Children = append(original.Children[0].Children, email, display)

	event, err := parseICalEvent(original)
	if err != nil {
		t.Fatal(err)
	}
	event.Summary = "After"
	updated := createICalEvent(event).Children[0]
	if updated.Props.Get(ical.PropSummary).Value != "After" {
		t.Fatal("summary was not updated")
	}
	if len(updated.Children) != 2 || updated.Children[0] != email || updated.Children[1] != display {
		t.Fatal("existing email and display alarms were not preserved")
	}
}

func TestCalendar_String(t *testing.T) {
	cal := Calendar{
		Path:        "/calendars/user/default",
		Name:        "My Calendar",
		Description: "Personal calendar",
	}

	assert.Equal(t, "/calendars/user/default", cal.Path)
	assert.Equal(t, "My Calendar", cal.Name)
	assert.Equal(t, "Personal calendar", cal.Description)
}

func TestEvent_Fields(t *testing.T) {
	event := Event{
		UID:         "test-uid",
		Summary:     "Test Summary",
		Description: "Test Description",
		Location:    "Test Location",
		Start:       time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC),
		End:         time.Date(2026, 1, 15, 11, 0, 0, 0, time.UTC),
		AllDay:      false,
		Organizer:   "org@example.com",
		Attendees:   []string{"a@example.com", "b@example.com"},
		Status:      "CONFIRMED",
		URL:         "https://example.com/event",
		ETag:        `"etag-123"`,
	}

	assert.Equal(t, "test-uid", event.UID)
	assert.Equal(t, "Test Summary", event.Summary)
	assert.Equal(t, "Test Description", event.Description)
	assert.Equal(t, "Test Location", event.Location)
	assert.Equal(t, time.Hour, event.End.Sub(event.Start))
	assert.False(t, event.AllDay)
	assert.Equal(t, "org@example.com", event.Organizer)
	assert.Len(t, event.Attendees, 2)
	assert.Equal(t, "CONFIRMED", event.Status)
	assert.Equal(t, "https://example.com/event", event.URL)
	assert.Equal(t, `"etag-123"`, event.ETag)
}

func TestConfig_Fields(t *testing.T) {
	cfg := Config{
		URL:      "https://caldav.example.com/",
		Email:    "user@example.com",
		Password: "secret",
	}

	assert.Equal(t, "https://caldav.example.com/", cfg.URL)
	assert.Equal(t, "user@example.com", cfg.Email)
	assert.Equal(t, "secret", cfg.Password)
}

const recurringSeriesICS = `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//sogcli-fixture//EN
BEGIN:VTIMEZONE
TZID:America/Los_Angeles
BEGIN:STANDARD
DTSTART:19701101T020000
TZOFFSETFROM:-0700
TZOFFSETTO:-0800
END:STANDARD
END:VTIMEZONE
BEGIN:VEVENT
UID:series@example.invalid
DTSTAMP:20260101T000000Z
SUMMARY:Standup
LOCATION:Room
CATEGORIES:work
DTSTART;TZID=America/Los_Angeles:20260105T100000
DTEND;TZID=America/Los_Angeles:20260105T110000
RRULE:FREQ=WEEKLY
EXDATE;TZID=America/Los_Angeles:20260112T100000
BEGIN:VALARM
ACTION:EMAIL
TRIGGER:-PT15M
ATTENDEE:mailto:owner@example.invalid
END:VALARM
END:VEVENT
BEGIN:VEVENT
UID:series@example.invalid
DTSTAMP:20260101T000000Z
RECURRENCE-ID;TZID=America/Los_Angeles:20260119T100000
SUMMARY:Standup
LOCATION:Offsite
DTSTART;TZID=America/Los_Angeles:20260119T120000
DTEND;TZID=America/Los_Angeles:20260119T130000
END:VEVENT
END:VCALENDAR
`

func TestUpdateByUIDPreservesRecurringSeries(t *testing.T) {
	stored := recurringSeriesICS
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if r.URL.Path != "/calendar/series.ics" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/calendar")
			fmt.Fprint(w, stored)
		case http.MethodPut:
			if r.URL.Path != "/calendar/series.ics" {
				http.NotFound(w, r)
				return
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			stored = string(body)
			w.WriteHeader(http.StatusNoContent)
		case "REPORT":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			data := strings.ReplaceAll(stored, "PRODID:-//sogcli-fixture//EN", "")
			if strings.Contains(string(body), "expand") {
				expanded, err := expandWeeklyFixture(stored, string(body))
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				data = expanded
			}
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">
<d:response><d:href>/calendar/series.ics</d:href><d:propstat><d:prop>
<d:getetag>"series"</d:getetag><c:calendar-data><![CDATA[%s]]></c:calendar-data>
</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, data)
		default:
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	client, err := Connect(Config{URL: server.URL})
	require.NoError(t, err)
	ctx := context.Background()
	event, err := client.GetEvent(ctx, "/calendar/", "series@example.invalid")
	require.NoError(t, err)
	assert.Equal(t, "Room", event.Location)
	online := "Online"
	require.NoError(t, client.UpdateEvent(ctx, "/calendar/", event, EventChanges{Location: &online}))

	updated, err := ical.NewDecoder(strings.NewReader(stored)).Decode()
	require.NoError(t, err)
	master, err := seriesMaster(updated, "series@example.invalid")
	require.NoError(t, err)
	assert.Equal(t, "Online", master.Props.Get(ical.PropLocation).Value)
	assert.Equal(t, "FREQ=WEEKLY", master.Props.Get(ical.PropRecurrenceRule).Value)
	assert.Equal(t, "20260112T100000", master.Props.Get("EXDATE").Value)
	assert.Equal(t, "America/Los_Angeles", master.Props.Get(ical.PropDateTimeStart).Params.Get(ical.PropTimezoneID))
	assert.Equal(t, "work", master.Props.Get("CATEGORIES").Value)
	require.Len(t, master.Children, 1)
	assert.Equal(t, "EMAIL", master.Children[0].Props.Get("ACTION").Value)
	var exception *ical.Component
	var timezone bool
	for _, child := range updated.Children {
		if child.Name == ical.CompTimezone {
			timezone = child.Props.Get(ical.PropTimezoneID).Value == "America/Los_Angeles"
		}
		if child.Name == ical.CompEvent && child.Props.Get(ical.PropRecurrenceID) != nil {
			exception = child
		}
	}
	assert.True(t, timezone, "timezone component was not preserved")
	require.NotNil(t, exception)
	assert.Equal(t, "Offsite", exception.Props.Get(ical.PropLocation).Value)
	assert.Equal(t, "20260119T120000", exception.Props.Get(ical.PropDateTimeStart).Value)

	loc, err := time.LoadLocation("America/Los_Angeles")
	require.NoError(t, err)
	events, err := client.ListEvents(ctx, "/calendar/", time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), time.Date(2026, 2, 3, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	want := []struct {
		start    time.Time
		location string
	}{
		{time.Date(2026, 1, 5, 10, 0, 0, 0, loc), "Online"},
		{time.Date(2026, 1, 19, 12, 0, 0, 0, loc), "Offsite"},
		{time.Date(2026, 1, 26, 10, 0, 0, 0, loc), "Online"},
		{time.Date(2026, 2, 2, 10, 0, 0, 0, loc), "Online"},
	}
	require.Len(t, events, len(want))
	for i, item := range want {
		assert.True(t, item.start.Equal(events[i].Start), "occurrence %d start = %s, want %s", i, events[i].Start, item.start)
		assert.Equal(t, item.location, events[i].Location)
	}
}

func TestUpdateByUIDPreservesOrdinaryEvent(t *testing.T) {
	stored := `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//sogcli-fixture//EN
BEGIN:VEVENT
UID:plain@example.invalid
DTSTAMP:20260101T000000Z
SUMMARY:Before
DESCRIPTION:Keep me
LOCATION:Room
DTSTART:20260115T100000Z
DTEND:20260115T110000Z
BEGIN:VALARM
ACTION:DISPLAY
TRIGGER:-PT5M
END:VALARM
END:VEVENT
END:VCALENDAR
`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "text/calendar")
			fmt.Fprint(w, stored)
		case http.MethodPut:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			stored = string(body)
			w.WriteHeader(http.StatusNoContent)
		case "REPORT":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">
<d:response><d:href>/calendar/plain.ics</d:href><d:propstat><d:prop>
<d:getetag>"plain"</d:getetag><c:calendar-data><![CDATA[%s]]></c:calendar-data>
</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, stored)
		default:
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	client, err := Connect(Config{URL: server.URL})
	require.NoError(t, err)
	event, err := client.GetEvent(context.Background(), "/calendar/", "plain@example.invalid")
	require.NoError(t, err)
	title := "After"
	location := "Zoom"
	require.NoError(t, client.UpdateEvent(context.Background(), "/calendar/", event, EventChanges{Summary: &title, Location: &location}))

	updated, err := ical.NewDecoder(strings.NewReader(stored)).Decode()
	require.NoError(t, err)
	master, err := seriesMaster(updated, "plain@example.invalid")
	require.NoError(t, err)
	assert.Equal(t, "After", master.Props.Get(ical.PropSummary).Value)
	assert.Equal(t, "Zoom", master.Props.Get(ical.PropLocation).Value)
	assert.Equal(t, "Keep me", master.Props.Get(ical.PropDescription).Value)
	require.Len(t, master.Children, 1)
	assert.Equal(t, "DISPLAY", master.Children[0].Props.Get("ACTION").Value)
}

func TestExplicitMaskPreservesUnrequestedTimes(t *testing.T) {
	unparsed := `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//sogcli-fixture//EN
BEGIN:VEVENT
UID:mask@example.invalid
DTSTAMP:20260101T000000Z
SUMMARY:Standup
LOCATION:Room
DTSTART;TZID=Not/AZone:20260105T100000
DURATION:PT1H
END:VEVENT
END:VCALENDAR
`
	cal, err := ical.NewDecoder(strings.NewReader(unparsed)).Decode()
	require.NoError(t, err)
	master, err := seriesMaster(cal, "mask@example.invalid")
	require.NoError(t, err)
	event := parseEventComponent(master)
	event.source = cal
	event.master = master
	require.True(t, event.Start.IsZero(), "unparsable start must not become a guessed time")

	location := "Online"
	require.True(t, patchSeriesMaster(&event, EventChanges{Location: &location}))
	assert.Equal(t, "Online", master.Props.Get(ical.PropLocation).Value)
	assert.Equal(t, "20260105T100000", master.Props.Get(ical.PropDateTimeStart).Value)
	assert.Equal(t, "Not/AZone", master.Props.Get(ical.PropDateTimeStart).Params.Get(ical.PropTimezoneID))
	assert.Equal(t, "PT1H", master.Props.Get(ical.PropDuration).Value)
	assert.Nil(t, master.Props.Get(ical.PropDateTimeEnd))
	durationEnd := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	require.True(t, patchSeriesMaster(&event, EventChanges{End: &durationEnd}))
	assert.Equal(t, "20260105T100000", master.Props.Get(ical.PropDateTimeStart).Value)
	assert.Nil(t, master.Props.Get(ical.PropDuration))
	durationWrote := master.Props.Get(ical.PropDateTimeEnd)
	require.NotNil(t, durationWrote)
	durationParsed, err := durationWrote.DateTime(time.UTC)
	require.NoError(t, err)
	assert.True(t, durationParsed.Equal(durationEnd))

	open := `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//sogcli-fixture//EN
BEGIN:VEVENT
UID:open@example.invalid
DTSTAMP:20260101T000000Z
SUMMARY:Open
DTSTART:20260115T100000Z
END:VEVENT
END:VCALENDAR
`
	openCal, err := ical.NewDecoder(strings.NewReader(open)).Decode()
	require.NoError(t, err)
	openMaster, err := seriesMaster(openCal, "open@example.invalid")
	require.NoError(t, err)
	openEvent := parseEventComponent(openMaster)
	openEvent.master = openMaster
	end := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	require.True(t, patchSeriesMaster(&openEvent, EventChanges{End: &end}))
	assert.Equal(t, "20260115T100000Z", openMaster.Props.Get(ical.PropDateTimeStart).Value)
	assert.Nil(t, openMaster.Props.Get(ical.PropDuration))
	wrote := openMaster.Props.Get(ical.PropDateTimeEnd)
	require.NotNil(t, wrote)
	parsed, err := wrote.DateTime(time.UTC)
	require.NoError(t, err)
	assert.True(t, parsed.Equal(end))
}

func expandWeeklyFixture(raw, request string) (string, error) {
	var query struct {
		Expand *struct {
			Start string `xml:"start,attr"`
			End   string `xml:"end,attr"`
		} `xml:"prop>calendar-data>expand"`
	}
	if err := xml.NewDecoder(strings.NewReader(request)).Decode(&query); err != nil {
		return "", err
	}
	if query.Expand == nil {
		return "", fmt.Errorf("expand request missing")
	}
	rangeStart, err := time.Parse("20060102T150405Z", query.Expand.Start)
	if err != nil {
		return "", err
	}
	rangeEnd, err := time.Parse("20060102T150405Z", query.Expand.End)
	if err != nil {
		return "", err
	}
	cal, err := ical.NewDecoder(strings.NewReader(raw)).Decode()
	if err != nil {
		return "", err
	}
	var master *ical.Component
	exceptions := map[string]*ical.Component{}
	for _, child := range cal.Children {
		if child.Name != ical.CompEvent {
			continue
		}
		if child.Props.Get(ical.PropRecurrenceID) == nil {
			master = child
			continue
		}
		exceptions[child.Props.Get(ical.PropRecurrenceID).Value] = child
	}
	if master == nil {
		return "", fmt.Errorf("no series master")
	}
	rrule := master.Props.Get(ical.PropRecurrenceRule)
	if rrule == nil || !strings.Contains(rrule.Value, "FREQ=WEEKLY") {
		return "", fmt.Errorf("series rule was not preserved")
	}
	startProp := master.Props.Get(ical.PropDateTimeStart)
	start, err := startProp.DateTime(time.UTC)
	if err != nil {
		return "", err
	}
	endProp := master.Props.Get(ical.PropDateTimeEnd)
	end, err := endProp.DateTime(time.UTC)
	if err != nil {
		return "", err
	}
	excluded := map[string]bool{}
	if exdate := master.Props.Get("EXDATE"); exdate != nil {
		excluded[exdate.Value] = true
	}
	var b strings.Builder
	b.WriteString("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//sogcli-fixture//EN\r\n")
	for cursor := start; cursor.Before(rangeEnd); cursor = cursor.AddDate(0, 0, 7) {
		if cursor.Before(rangeStart) {
			continue
		}
		stamp := cursor.Format("20060102T150405")
		if excluded[stamp] {
			continue
		}
		component := master
		occurrenceStart, occurrenceEnd := cursor, cursor.Add(end.Sub(start))
		if exception := exceptions[stamp]; exception != nil {
			component = exception
			occurrenceStart, err = exception.Props.Get(ical.PropDateTimeStart).DateTime(time.UTC)
			if err != nil {
				return "", err
			}
			occurrenceEnd, err = exception.Props.Get(ical.PropDateTimeEnd).DateTime(time.UTC)
			if err != nil {
				return "", err
			}
		}
		fmt.Fprintf(&b, "BEGIN:VEVENT\r\nUID:%s\r\nSUMMARY:%s\r\nLOCATION:%s\r\nDTSTART:%s\r\nDTEND:%s\r\nEND:VEVENT\r\n",
			component.Props.Get(ical.PropUID).Value,
			component.Props.Get(ical.PropSummary).Value,
			component.Props.Get(ical.PropLocation).Value,
			occurrenceStart.UTC().Format("20060102T150405Z"),
			occurrenceEnd.UTC().Format("20060102T150405Z"))
	}
	b.WriteString("END:VCALENDAR\r\n")
	return b.String(), nil
}
