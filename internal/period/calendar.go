package period

import (
	"time"
)

// Beijing uses a fixed UTC+8 offset, including in distroless images.
var Beijing = time.FixedZone("Asia/Shanghai", 8*60*60)

func Midnight(t time.Time) time.Time {
	local := t.In(Beijing)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, Beijing)
}
