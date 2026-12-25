package address

import "testing"

func TestABA(t *testing.T) {
	// The first two are published by the Federal Reserve and by a bank, the last one
	// is made up.
	for _, good := range []string{"011000015", "021000021", "123456780"} {
		if !ABA(good) {
			t.Error("rejected", good)
		}
	}
	for name, bad := range map[string]string{
		"empty": "", "short": "02100002", "long": "0210000210", "last digit": "021000022", "transposed": "012000021",
		"zeros": "000000000", "letter": "02100002l", "other digits": "０21000021",
	} {
		if ABA(bad) {
			t.Error("accepted", name)
		}
	}
	// Every single wrong digit is found, whatever its place.
	for i := range 9 {
		for d := byte('0'); d <= '9'; d++ {
			v := []byte("021000021")
			if v[i] == d {
				continue
			}
			if v[i] = d; ABA(string(v)) {
				t.Error("accepted", string(v))
			}
		}
	}
}
