package walletrecon

import "time"

// Day is the business day on which a moment falls in the zone of the accounts.
func Day(at time.Time, zone string) (time.Time, error) {
	loc, err := place(zone)
	if err != nil {
		return time.Time{}, err
	}
	y, m, d := at.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC), nil
}

// DayEnd is the midnight that ends a business day. A day is not always 24 hours long.
func DayEnd(day time.Time, zone string) (time.Time, error) {
	loc, err := place(zone)
	if err != nil {
		return time.Time{}, err
	}
	y, m, d := day.Date()
	end := time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	if h, m, s := end.Clock(); h+m+s != 0 {
		return time.Time{}, ErrInvalid // The clocks skip this midnight.
	}
	return end.UTC(), nil
}

func place(zone string) (*time.Location, error) {
	if zone == "" || zone == "Local" {
		return nil, ErrInvalid
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, ErrInvalid
	}
	return loc, nil
}
