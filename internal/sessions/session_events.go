package sessions

import (
	"slices"

	"github.com/braedonsaunders/ether/internal/frontend"
)

// sessionEvent provides lifecycle metadata for socket and cluster subscribers.
// Subscribers that need session details fetch a fresh snapshot from the broker.
func sessionEvent(kind string, session frontend.Session, timeline *frontend.Timeline) frontend.Event {
	session.MediaPath = ""
	session.Device.Client = ""
	session.Media = nil
	session.Capabilities = nil
	if timeline != nil && timeline.ThroughputBps != 0 {
		observation := *timeline
		observation.ThroughputBps = 0
		timeline = &observation
	}
	return frontend.Event{Type: kind, ViewerID: session.ViewerID, Item: session.Item, SessionID: session.ID, Session: &session, Timeline: timeline}
}

// snapshotEvent gives one subscriber ownership of every mutable payload field.
func snapshotEvent(event frontend.Event) frontend.Event {
	event.RowIDs = slices.Clone(event.RowIDs)
	event.Command = clonePtr(event.Command)
	if event.Session != nil {
		session := cloneSession(*event.Session)
		event.Session = &session
	}
	if event.Timeline != nil {
		timeline := *event.Timeline
		timeline.AudioStreamIndex = clonePtr(timeline.AudioStreamIndex)
		timeline.SubtitleStreamIndex = clonePtr(timeline.SubtitleStreamIndex)
		event.Timeline = &timeline
	}
	return event
}
