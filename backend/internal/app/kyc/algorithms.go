package kyc

import (
	"slices"
	"time"
)

// algorithms are what a pattern cannot say. Each one runs after the pattern of
// its type, so the characters and the length are right by then.
var algorithms = map[string]func(*Matrix, string) bool{
	"iso3166-1-alpha2": func(m *Matrix, v string) bool { return slices.Contains(m.countries, v) },
	"usStates":         func(m *Matrix, v string) bool { return slices.Contains(m.UsStates, v) },
	"calendarDate":     func(_ *Matrix, v string) bool { _, err := time.Parse(time.DateOnly, v); return err == nil },
	"gb11643Mod11_2":   func(_ *Matrix, v string) bool { return residentNumber(v) },
	"ssnAssignedRange": func(_ *Matrix, v string) bool { return assignedSSN(v) },
}

// residentNumber checks the last character of a Chinese identity number.
func residentNumber(v string) bool {
	sum := 0
	for i, weight := range []int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2} {
		sum += weight * int(v[i]-'0')
	}
	return "10X98765432"[sum%11] == v[17]
}

// assignedSSN refuses the areas, groups and serials that are never given out.
func assignedSSN(v string) bool {
	area, group, serial := v[:3], v[4:6], v[7:]
	return area != "000" && area != "666" && area < "900" && group != "00" && serial != "0000"
}
