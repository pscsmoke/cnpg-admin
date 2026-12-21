package support

// Level grades one check.
type Level string

const (
	OK       Level = "ok"
	Warning  Level = "warning"
	Critical Level = "critical"
	// Unknown: the check could not tell, such as a version newer than the
	// release table. It never raises the overall level.
	Unknown Level = "unknown"
)

func (l Level) rank() int {
	switch l {
	case Critical:
		return 3
	case Warning:
		return 2
	case OK:
		return 1
	}
	return 0
}

// Worse returns the more severe of two levels.
func Worse(a, b Level) Level {
	if b.rank() > a.rank() {
		return b
	}
	return a
}

// AtLeast reports whether l is as severe as min.
func (l Level) AtLeast(min Level) bool { return l.rank() >= min.rank() }

// ParseLevel reads a --fail-on value.
func ParseLevel(s string) (Level, bool) {
	switch Level(s) {
	case Warning, Critical:
		return Level(s), true
	}
	return "", false
}

// Finding is one thing worth telling.
type Finding struct {
	Level Level  `json:"level"`
	Text  string `json:"text"`
}
