package tracker

import "time"

const (
	dayStartHour = 2 // a new day starts at 02:00 local time
	dayFormat    = time.DateOnly
)

// dayOf returns the day a moment counts towards.
// Example: Jan 2 at 01:59 -> "2026-01-01", at 02:00 -> "2026-01-02".
//
// It compares the wall clock instead of subtracting two hours, which would be
// off by one hour on nights when daylight saving time changes.
func dayOf(at time.Time, zone *time.Location) string {
	local := at.In(zone)
	if local.Hour() < dayStartHour {
		local = local.AddDate(0, 0, -1)
	}

	return local.Format(dayFormat)
}

func loadZone(name string) (*time.Location, error) {
	// Go reads "" as UTC and "Local" as the server's zone; neither is a user's choice.
	if name == "" || name == "Local" {
		return nil, ErrBadTimezone
	}

	zone, err := time.LoadLocation(name)
	if err != nil {
		return nil, ErrBadTimezone
	}

	return zone, nil
}
