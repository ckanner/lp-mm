package address

import "strings"

// ABA checks the routing number of a bank in the United States by its checksum. That
// a bank with this number exists is another question.
func ABA(routing string) bool {
	if len(routing) != 9 || strings.Trim(routing, "0123456789") != "" || strings.Trim(routing, "0") == "" {
		return false
	}
	sum := 0
	for i, weight := range [9]int{3, 7, 1, 3, 7, 1, 3, 7, 1} {
		sum += weight * int(routing[i]-'0')
	}
	return sum%10 == 0
}
