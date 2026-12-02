// Package caldav provides a CalDAV client for calendar operations.
package caldav

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"
)

// Client wraps a CalDAV client with convenience methods.
type Client struct {
	client   *caldav.Client
	email    string
	calURL   string
	calendar *caldav.Calendar
}

// Config holds CalDAV connection configuration.
type Config struct {
	URL      string // CalDAV server URL
	Email    string // Account email (for auth)
	Password string // Account password
}

// Task represents a VTODO task.
type Task struct {
	UID         string    `json:"uid"`
	Summary     string    `json:"summary"`
	Description string    `json:"description,omitempty"`
	Due         time.Time `json:"due,omitempty"`
	Start       time.Time `json:"start,omitempty"`
	Completed   time.Time `json:"completed,omitempty"`
	Status      string    `json:"status"`             // NEEDS-ACTION, IN-PROCESS, COMPLETED, CANCELLED
	Priority    int       `json:"priority,omitempty"` // 1-9, 1=highest
	Percent     int       `json:"percent,omitempty"`  // 0-100
	Categories  []string  `json:"categories,omitempty"`
	ETag        string    `json:"etag,omitempty"`
}

// TaskStatus constants
const (
	TaskStatusNeedsAction = "NEEDS-ACTION"
	TaskStatusInProcess   = "IN-PROCESS"
	TaskStatusCompleted   = "COMPLETED"
	TaskStatusCancelled   = "CANCELLED"
)

// Event represents a calendar event.
type Event struct {
	UID         string    `json:"uid"`
	Summary     string    `json:"summary"`
	Description string    `json:"description,omitempty"`
	Location    string    `json:"location,omitempty"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	AllDay      bool      `json:"all_day,omitempty"`
	Organizer   string    `json:"organizer,omitempty"`
	Attendees   []string  `json:"attendees,omitempty"`
	Status      string    `json:"status,omitempty"`
	URL         string    `json:"url,omitempty"`
	ETag        string    `json:"etag,omitempty"`
	alarms      []*ical.Component
	source      *ical.Calendar
	objectPath  string
	master      *ical.Component
}

// EventChanges is the explicit field mask for an update. A nil field was not requested.
type EventChanges struct {
	Summary     *string
	Description *string
	Location    *string
	Start       *time.Time
	AllDay      *bool
	End         *time.Time
}

// Reminder is the readable portion of an iCalendar alarm.
type Reminder struct {
	Action  string `json:"action"`
	Trigger string `json:"trigger"`
	Related string `json:"related,omitempty"`
}

// Reminders returns the event's configured alarms without changing them.
func (e *Event) Reminders() []Reminder {
	var reminders []Reminder
	for _, alarm := range e.alarms {
		var reminder Reminder
		if action := alarm.Props.Get("ACTION"); action != nil {
			reminder.Action = action.Value
		}
		if trigger := alarm.Props.Get("TRIGGER"); trigger != nil {
			reminder.Trigger = trigger.Value
			reminder.Related = trigger.Params.Get("RELATED")
		}
		reminders = append(reminders, reminder)
	}
	return reminders
}

// AddEmailReminder adds an alarm for the signed-in calendar account, not an invitation.
func (c *Client) AddEmailReminder(event *Event, minutes int) error {
	if minutes <= 0 {
		return fmt.Errorf("email reminder minutes must be positive")
	}
	alarm := ical.NewComponent(ical.CompAlarm)
	alarm.Props.SetText("ACTION", "EMAIL")
	trigger := ical.NewProp("TRIGGER")
	trigger.Value = fmt.Sprintf("-PT%dM", minutes)
	alarm.Props.Set(trigger)
	alarm.Props.SetText(ical.PropSummary, event.Summary)
	alarm.Props.SetText(ical.PropDescription, "Calendar reminder: "+event.Summary)
	attendee := ical.NewProp(ical.PropAttendee)
	attendee.Value = "mailto:" + c.email
	alarm.Props.Add(attendee)
	event.alarms = append(event.alarms, alarm)
	return nil
}

// Calendar represents a calendar.
type Calendar struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Color       string `json:"color,omitempty"`
}

// Connect establishes a connection to a CalDAV server.
func Connect(cfg Config) (*Client, error) {
	httpClient := webdav.HTTPClientWithBasicAuth(http.DefaultClient, cfg.Email, cfg.Password)

	client, err := caldav.NewClient(httpClient, cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("failed to create CalDAV client: %w", err)
	}

	return &Client{
		client: client,
		email:  cfg.Email,
		calURL: cfg.URL,
	}, nil
}

// Close closes the client connection.
func (c *Client) Close() error {
	// CalDAV is stateless HTTP, nothing to close
	return nil
}

// FindCalendars discovers available calendars.
func (c *Client) FindCalendars(ctx context.Context) ([]Calendar, error) {
	// First find the calendar home set
	principal, err := c.client.FindCurrentUserPrincipal(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to find principal: %w", err)
	}

	homeSet, err := c.client.FindCalendarHomeSet(ctx, principal)
	if err != nil {
		return nil, fmt.Errorf("failed to find calendar home set: %w", err)
	}

	cals, err := c.client.FindCalendars(ctx, homeSet)
	if err != nil {
		return nil, fmt.Errorf("failed to find calendars: %w", err)
	}

	result := make([]Calendar, 0, len(cals))
	for _, cal := range cals {
		result = append(result, Calendar{
			Path:        cal.Path,
			Name:        cal.Name,
			Description: cal.Description,
		})
	}
	return result, nil
}

// ListEvents retrieves expanded event occurrences within a time range.
func (c *Client) ListEvents(ctx context.Context, calPath string, start, end time.Time) ([]Event, error) {
	query := &caldav.CalendarQuery{
		CompRequest: caldav.CalendarCompRequest{
			Name:   "VCALENDAR",
			Expand: &caldav.CalendarExpandRequest{Start: start, End: end},
			Props: []string{
				"VERSION",
			},
			Comps: []caldav.CalendarCompRequest{{
				Name: "VEVENT",
				Props: []string{
					"UID",
					"SUMMARY",
					"DESCRIPTION",
					"LOCATION",
					"DTSTART",
					"DTEND",
					"DURATION",
					"ORGANIZER",
					"ATTENDEE",
					"STATUS",
					"URL",
				},
			}},
		},
		CompFilter: caldav.CompFilter{
			Name: "VCALENDAR",
			Comps: []caldav.CompFilter{{
				Name:  "VEVENT",
				Start: start,
				End:   end,
			}},
		},
	}

	objects, err := c.client.QueryCalendar(ctx, calPath, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query calendar: %w", err)
	}

	events := make([]Event, 0, len(objects))
	for _, obj := range objects {
		occurrences, err := parseICalEvents(obj.Data)
		if err != nil {
			continue // Skip malformed events
		}
		for _, event := range occurrences {
			event.ETag = obj.ETag
			events = append(events, event)
		}
	}

	return events, nil
}

// GetEvent retrieves a single event by UID.
func (c *Client) GetEvent(ctx context.Context, calPath, uid string) (*Event, error) {
	// Query for the specific UID, including its nested alarm components.
	query := &caldav.CalendarQuery{
		CompRequest: caldav.CalendarCompRequest{
			Name: "VCALENDAR",
			Comps: []caldav.CalendarCompRequest{{
				Name: "VEVENT", AllProps: true, AllComps: true,
			}},
		},
		CompFilter: caldav.CompFilter{
			Name: "VCALENDAR",
			Comps: []caldav.CompFilter{{
				Name: "VEVENT",
				Props: []caldav.PropFilter{{
					Name:      "UID",
					TextMatch: &caldav.TextMatch{Text: uid},
				}},
			}},
		},
	}

	objects, err := c.client.QueryCalendar(ctx, calPath, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query calendar: %w", err)
	}

	if len(objects) == 0 {
		return nil, fmt.Errorf("event not found: %s", uid)
	}

	for i := range objects {
		master, err := seriesMaster(objects[i].Data, uid)
		if err != nil {
			continue
		}
		event := parseEventComponent(master)
		event.ETag = objects[i].ETag
		event.source = objects[i].Data
		event.objectPath = objects[i].Path
		event.master = master
		return &event, nil
	}
	return nil, fmt.Errorf("series master not found: %s", uid)
}

// CreateEvent creates a new event.
func (c *Client) CreateEvent(ctx context.Context, calPath string, event *Event) error {
	cal := createICalEvent(event)
	_, err := c.client.PutCalendarObject(ctx, calPath+"/"+event.UID+".ics", cal)
	if err != nil {
		return fmt.Errorf("failed to create event: %w", err)
	}
	return nil
}

// UpdateEvent writes requested field changes onto the series master.
// A fetched event keeps its recurrence rule, exceptions, alarms, time zone,
// and unrelated calendar data. An event built locally is still written as a
// single appointment. This does not edit one occurrence.
func (c *Client) UpdateEvent(ctx context.Context, calPath string, event *Event, changes EventChanges) error {
	var cal *ical.Calendar
	path := calPath + "/" + event.UID + ".ics"
	if event.source != nil && event.master != nil {
		if event.objectPath == "" {
			return fmt.Errorf("event resource path not found: %s", event.UID)
		}
		path = event.objectPath
		// A calendar-query REPORT may return a projection, not the full resource.
		object, err := c.client.GetCalendarObject(ctx, path)
		if err != nil {
			return fmt.Errorf("failed to fetch full event resource: %w", err)
		}
		cal = object.Data
		master, err := seriesMaster(cal, event.UID)
		if err != nil {
			return err
		}
		current := parseEventComponent(master)
		current.master = master
		if !patchSeriesMaster(&current, changes) {
			return nil
		}
	} else {
		cal = createICalEvent(event)
	}
	_, err := c.client.PutCalendarObject(ctx, path, cal)
	if err != nil {
		return fmt.Errorf("failed to update event: %w", err)
	}
	return nil
}

// DeleteEvent deletes an event.
func (c *Client) DeleteEvent(ctx context.Context, calPath, uid string) error {
	err := c.client.RemoveAll(ctx, calPath+"/"+uid+".ics")
	if err != nil {
		return fmt.Errorf("failed to delete event: %w", err)
	}
	return nil
}

// Tasks

// ListTasks retrieves tasks from a calendar/task list.
func (c *Client) ListTasks(ctx context.Context, calPath string, includeCompleted bool) ([]Task, error) {
	query := &caldav.CalendarQuery{
		CompRequest: caldav.CalendarCompRequest{
			Name: "VCALENDAR",
			Comps: []caldav.CalendarCompRequest{{
				Name: "VTODO",
				Props: []string{
					"UID", "SUMMARY", "DESCRIPTION", "DUE", "DTSTART",
					"COMPLETED", "STATUS", "PRIORITY", "PERCENT-COMPLETE", "CATEGORIES",
				},
			}},
		},
		CompFilter: caldav.CompFilter{
			Name: "VCALENDAR",
			Comps: []caldav.CompFilter{{
				Name: "VTODO",
			}},
		},
	}

	objects, err := c.client.QueryCalendar(ctx, calPath, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query tasks: %w", err)
	}

	tasks := make([]Task, 0, len(objects))
	for _, obj := range objects {
		task, err := parseICalTask(obj.Data)
		if err != nil {
			continue
		}
		// Filter completed if requested
		if !includeCompleted && task.Status == TaskStatusCompleted {
			continue
		}
		task.ETag = obj.ETag
		tasks = append(tasks, *task)
	}

	return tasks, nil
}

// GetTask retrieves a single task by UID.
func (c *Client) GetTask(ctx context.Context, calPath, uid string) (*Task, error) {
	// Use findTaskByUID which iterates through all tasks
	// This is more compatible with various CalDAV servers
	return c.findTaskByUID(ctx, calPath, uid)
}

// CreateTask creates a new task.
func (c *Client) CreateTask(ctx context.Context, calPath string, task *Task) error {
	cal := createICalTask(task)
	_, err := c.client.PutCalendarObject(ctx, calPath+"/"+task.UID+".ics", cal)
	if err != nil {
		return fmt.Errorf("failed to create task: %w", err)
	}
	return nil
}

// UpdateTask updates an existing task.
func (c *Client) UpdateTask(ctx context.Context, calPath string, task *Task) error {
	cal := createICalTask(task)
	_, err := c.client.PutCalendarObject(ctx, calPath+"/"+task.UID+".ics", cal)
	if err != nil {
		return fmt.Errorf("failed to update task: %w", err)
	}
	return nil
}

// DeleteTask deletes a task.
func (c *Client) DeleteTask(ctx context.Context, calPath, uid string) error {
	err := c.client.RemoveAll(ctx, calPath+"/"+uid+".ics")
	if err != nil {
		return fmt.Errorf("failed to delete task: %w", err)
	}
	return nil
}

// CompleteTask marks a task as completed.
func (c *Client) CompleteTask(ctx context.Context, calPath, uid string) error {
	task, err := c.findTaskByUID(ctx, calPath, uid)
	if err != nil {
		return err
	}
	task.Status = TaskStatusCompleted
	task.Completed = time.Now()
	task.Percent = 100
	return c.UpdateTask(ctx, calPath, task)
}

// UncompleteTask marks a task as not completed.
func (c *Client) UncompleteTask(ctx context.Context, calPath, uid string) error {
	task, err := c.findTaskByUID(ctx, calPath, uid)
	if err != nil {
		return err
	}
	task.Status = TaskStatusNeedsAction
	task.Completed = time.Time{}
	task.Percent = 0
	return c.UpdateTask(ctx, calPath, task)
}

// findTaskByUID finds a task by iterating through all tasks.
// This is a workaround for servers that don't support PropFilter well.
func (c *Client) findTaskByUID(ctx context.Context, calPath, uid string) (*Task, error) {
	tasks, err := c.ListTasks(ctx, calPath, true)
	if err != nil {
		return nil, err
	}
	for _, t := range tasks {
		if t.UID == uid {
			return &t, nil
		}
	}
	return nil, fmt.Errorf("task not found: %s", uid)
}

// parseICalEvent returns the first event for single-resource operations.
func parseICalEvent(cal *ical.Calendar) (*Event, error) {
	events, err := parseICalEvents(cal)
	if err != nil {
		return nil, err
	}
	return &events[0], nil
}

// seriesMaster is the VEVENT for this UID that has no RECURRENCE-ID.
func seriesMaster(cal *ical.Calendar, uid string) (*ical.Component, error) {
	if cal == nil {
		return nil, fmt.Errorf("nil calendar data")
	}
	var master *ical.Component
	for _, child := range cal.Children {
		if child.Name != ical.CompEvent {
			continue
		}
		prop := child.Props.Get(ical.PropUID)
		if prop == nil || prop.Value != uid || child.Props.Get(ical.PropRecurrenceID) != nil {
			continue
		}
		if master != nil {
			return nil, fmt.Errorf("multiple series masters for %s", uid)
		}
		master = child
	}
	if master == nil {
		return nil, fmt.Errorf("series master not found: %s", uid)
	}
	return master, nil
}

func parseEventComponent(child *ical.Component) Event {
	event := Event{}
	if prop := child.Props.Get(ical.PropUID); prop != nil {
		event.UID = prop.Value
	}
	if prop := child.Props.Get(ical.PropSummary); prop != nil {
		event.Summary = prop.Value
	}
	if prop := child.Props.Get(ical.PropDescription); prop != nil {
		event.Description = prop.Value
	}
	if prop := child.Props.Get(ical.PropLocation); prop != nil {
		event.Location = prop.Value
	}
	if prop := child.Props.Get(ical.PropOrganizer); prop != nil {
		event.Organizer = strings.TrimPrefix(prop.Value, "mailto:")
	}
	if prop := child.Props.Get(ical.PropStatus); prop != nil {
		event.Status = prop.Value
	}
	if prop := child.Props.Get(ical.PropURL); prop != nil {
		event.URL = prop.Value
	}
	if prop := child.Props.Get(ical.PropDateTimeStart); prop != nil {
		t, err := prop.DateTime(time.Local)
		if err == nil {
			event.Start = t
		}
		if prop.Params.Get(ical.ParamValue) == "DATE" {
			event.AllDay = true
		}
	}
	if prop := child.Props.Get(ical.PropDateTimeEnd); prop != nil {
		t, err := prop.DateTime(time.Local)
		if err == nil {
			event.End = t
		}
	} else if prop := child.Props.Get(ical.PropDuration); prop != nil {
		dur, err := prop.Duration()
		if err == nil && !event.Start.IsZero() {
			event.End = event.Start.Add(dur)
		}
	}
	for _, prop := range child.Props[ical.PropAttendee] {
		event.Attendees = append(event.Attendees, strings.TrimPrefix(prop.Value, "mailto:"))
	}
	for _, component := range child.Children {
		if component.Name == ical.CompAlarm {
			event.alarms = append(event.alarms, component)
		}
	}
	return event
}

func propText(prop *ical.Prop) string {
	if prop == nil {
		return ""
	}
	return prop.Value
}

func setTextIfChanged(comp *ical.Component, name, value string) bool {
	if propText(comp.Props.Get(name)) == value {
		return false
	}
	if value == "" {
		comp.Props.Del(name)
		return true
	}
	comp.Props.SetText(name, value)
	return true
}

func setComponentTime(comp *ical.Component, name string, value time.Time, allDay bool) {
	prop := comp.Props.Get(name)
	if prop == nil {
		prop = ical.NewProp(name)
	}
	if allDay {
		prop.SetDate(value)
		comp.Props.Set(prop)
		return
	}
	if tzid := prop.Params.Get(ical.PropTimezoneID); tzid != "" {
		if loc, err := time.LoadLocation(tzid); err == nil {
			prop.SetDateTime(value.In(loc))
			comp.Props.Set(prop)
			return
		}
	}
	prop.SetDateTime(value)
	comp.Props.Set(prop)
}

// patchSeriesMaster writes only fields named by the command mask.
// Unrequested timestamps and DURATION stay as stored, even when parsing them failed.
func patchSeriesMaster(event *Event, changes EventChanges) bool {
	master := event.master
	changed := false
	if changes.Summary != nil {
		changed = setTextIfChanged(master, ical.PropSummary, *changes.Summary) || changed
	}
	if changes.Description != nil {
		changed = setTextIfChanged(master, ical.PropDescription, *changes.Description) || changed
	}
	if changes.Location != nil {
		changed = setTextIfChanged(master, ical.PropLocation, *changes.Location) || changed
	}
	allDay := event.AllDay
	if changes.AllDay != nil {
		allDay = *changes.AllDay
	}
	if changes.Start != nil {
		setComponentTime(master, ical.PropDateTimeStart, *changes.Start, allDay)
		changed = true
	}
	if changes.End != nil {
		setComponentTime(master, ical.PropDateTimeEnd, *changes.End, allDay)
		if master.Props.Get(ical.PropDuration) != nil {
			master.Props.Del(ical.PropDuration)
		}
		changed = true
	}
	if changed {
		stamp := ical.NewProp(ical.PropDateTimeStamp)
		stamp.SetDateTime(time.Now().UTC())
		master.Props.Set(stamp)
	}
	return changed
}

// parseICalEvents retains every VEVENT, including server-expanded occurrences.
func parseICalEvents(cal *ical.Calendar) ([]Event, error) {
	if cal == nil {
		return nil, fmt.Errorf("nil calendar data")
	}

	var events []Event
	for _, child := range cal.Children {
		if child.Name != ical.CompEvent {
			continue
		}
		events = append(events, parseEventComponent(child))
	}

	if len(events) == 0 {
		return nil, fmt.Errorf("no VEVENT found in calendar data")
	}
	return events, nil
}

// createICalEvent creates an iCalendar from an Event.
func createICalEvent(event *Event) *ical.Calendar {
	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropVersion, "2.0")
	cal.Props.SetText(ical.PropProductID, "-//sog//CalDAV Client//EN")

	vevent := ical.NewComponent(ical.CompEvent)
	vevent.Props.SetText(ical.PropUID, event.UID)
	vevent.Props.SetText(ical.PropSummary, event.Summary)

	if event.Description != "" {
		vevent.Props.SetText(ical.PropDescription, event.Description)
	}
	if event.Location != "" {
		vevent.Props.SetText(ical.PropLocation, event.Location)
	}
	if event.URL != "" {
		vevent.Props.SetText(ical.PropURL, event.URL)
	}
	if event.Status != "" {
		vevent.Props.SetText(ical.PropStatus, event.Status)
	}

	// Start and end times
	if event.AllDay {
		startProp := ical.NewProp(ical.PropDateTimeStart)
		startProp.SetDate(event.Start)
		vevent.Props.Set(startProp)

		endProp := ical.NewProp(ical.PropDateTimeEnd)
		endProp.SetDate(event.End)
		vevent.Props.Set(endProp)
	} else {
		startProp := ical.NewProp(ical.PropDateTimeStart)
		startProp.SetDateTime(event.Start)
		vevent.Props.Set(startProp)

		endProp := ical.NewProp(ical.PropDateTimeEnd)
		endProp.SetDateTime(event.End)
		vevent.Props.Set(endProp)
	}

	if event.Organizer != "" {
		vevent.Props.SetText(ical.PropOrganizer, "mailto:"+event.Organizer)
	}

	for _, attendee := range event.Attendees {
		prop := ical.NewProp(ical.PropAttendee)
		prop.Value = "mailto:" + attendee
		vevent.Props.Add(prop)
	}

	// DTSTAMP is required
	dtstamp := ical.NewProp(ical.PropDateTimeStamp)
	dtstamp.SetDateTime(time.Now().UTC())
	vevent.Props.Set(dtstamp)

	vevent.Children = append(vevent.Children, event.alarms...)
	cal.Children = append(cal.Children, vevent)
	return cal
}

// parseICalTask parses an iCalendar VTODO into a Task.
func parseICalTask(cal *ical.Calendar) (*Task, error) {
	if cal == nil {
		return nil, fmt.Errorf("nil calendar data")
	}

	for _, child := range cal.Children {
		if child.Name != ical.CompToDo {
			continue
		}

		task := &Task{
			Status: TaskStatusNeedsAction, // Default
		}

		// UID
		if prop := child.Props.Get(ical.PropUID); prop != nil {
			task.UID = prop.Value
		}

		// Summary
		if prop := child.Props.Get(ical.PropSummary); prop != nil {
			task.Summary = prop.Value
		}

		// Description
		if prop := child.Props.Get(ical.PropDescription); prop != nil {
			task.Description = prop.Value
		}

		// Status
		if prop := child.Props.Get(ical.PropStatus); prop != nil {
			task.Status = prop.Value
		}

		// Priority (1-9, 1=highest)
		if prop := child.Props.Get(ical.PropPriority); prop != nil {
			fmt.Sscanf(prop.Value, "%d", &task.Priority)
		}

		// Percent complete
		if prop := child.Props.Get(ical.PropPercentComplete); prop != nil {
			fmt.Sscanf(prop.Value, "%d", &task.Percent)
		}

		// Due date
		if prop := child.Props.Get(ical.PropDue); prop != nil {
			t, err := prop.DateTime(time.Local)
			if err == nil {
				task.Due = t
			}
		}

		// Start date
		if prop := child.Props.Get(ical.PropDateTimeStart); prop != nil {
			t, err := prop.DateTime(time.Local)
			if err == nil {
				task.Start = t
			}
		}

		// Completed date
		if prop := child.Props.Get(ical.PropCompleted); prop != nil {
			t, err := prop.DateTime(time.Local)
			if err == nil {
				task.Completed = t
			}
		}

		// Categories
		if prop := child.Props.Get(ical.PropCategories); prop != nil {
			task.Categories = strings.Split(prop.Value, ",")
		}

		return task, nil
	}

	return nil, fmt.Errorf("no VTODO found in calendar data")
}

// createICalTask creates an iCalendar from a Task.
func createICalTask(task *Task) *ical.Calendar {
	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropVersion, "2.0")
	cal.Props.SetText(ical.PropProductID, "-//sog//CalDAV Client//EN")

	vtodo := ical.NewComponent(ical.CompToDo)
	vtodo.Props.SetText(ical.PropUID, task.UID)
	vtodo.Props.SetText(ical.PropSummary, task.Summary)

	if task.Description != "" {
		vtodo.Props.SetText(ical.PropDescription, task.Description)
	}

	if task.Status != "" {
		vtodo.Props.SetText(ical.PropStatus, task.Status)
	}

	if task.Priority > 0 {
		priProp := ical.NewProp(ical.PropPriority)
		priProp.Value = fmt.Sprintf("%d", task.Priority)
		vtodo.Props.Set(priProp)
	}

	if task.Percent > 0 {
		pctProp := ical.NewProp(ical.PropPercentComplete)
		pctProp.Value = fmt.Sprintf("%d", task.Percent)
		vtodo.Props.Set(pctProp)
	}

	// Due date
	if !task.Due.IsZero() {
		dueProp := ical.NewProp(ical.PropDue)
		dueProp.SetDateTime(task.Due)
		vtodo.Props.Set(dueProp)
	}

	// Start date
	if !task.Start.IsZero() {
		startProp := ical.NewProp(ical.PropDateTimeStart)
		startProp.SetDateTime(task.Start)
		vtodo.Props.Set(startProp)
	}

	// Completed date
	if !task.Completed.IsZero() {
		completedProp := ical.NewProp(ical.PropCompleted)
		completedProp.SetDateTime(task.Completed)
		vtodo.Props.Set(completedProp)
	}

	// Categories
	if len(task.Categories) > 0 {
		vtodo.Props.SetText(ical.PropCategories, strings.Join(task.Categories, ","))
	}

	// DTSTAMP is required
	dtstamp := ical.NewProp(ical.PropDateTimeStamp)
	dtstamp.SetDateTime(time.Now().UTC())
	vtodo.Props.Set(dtstamp)

	cal.Children = append(cal.Children, vtodo)
	return cal
}
