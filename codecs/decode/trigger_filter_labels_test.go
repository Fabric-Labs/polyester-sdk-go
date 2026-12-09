package decode

import "testing"

// An unknown status or event type filter is refused before sending, uncoded,
// with a message that names the field.
func TestTriggerFilterLabelRefusalsNameTheField(t *testing.T) {
	if _, err := TriggerStatusFromLabel("done"); err == nil || err.Error() != `status "done" must be one of: created, armed, running, completed, canceled, failed, paused` {
		t.Fatalf("status: %v", err)
	}
	if _, err := TriggerEventTypeFromLabel("done"); err == nil || err.Error() != `event_type "done" must be one of: fired, canceled, updated, failed, activated, armed, fire_refused` {
		t.Fatalf("event_type: %v", err)
	}
}
