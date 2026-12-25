package termtext

import "fmt"

// Size returns a number of bytes with a unit of 1024, for a message to the
// user: "256 MiB" for a full number of a unit, as limits often are, else
// one digit after the point, for example "1.2 GiB".
func Size(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 5; v /= unit {
		div *= unit
		exp++
	}
	// A size of some full units below the largest one: "1536 MiB".
	for d, e := div, exp; e >= 0; d, e = d/unit, e-1 {
		if n%d == 0 && n/d < 10*unit {
			return fmt.Sprintf("%d %ciB", n/d, "KMGTPE"[e])
		}
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
