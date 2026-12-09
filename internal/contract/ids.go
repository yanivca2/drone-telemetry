package contract

// maxDroneIDLen is the longest drone_id accepted.
const maxDroneIDLen = 64

// ValidDroneID reports whether id is a well-formed drone name such as
// drn-0042: 1 to 64 letters, digits, '.', '_' or '-', starting with a letter
// or digit. The server rejects batches from any other name, so agents check
// theirs when they start.
func ValidDroneID(id string) bool {
	if id == "" || len(id) > maxDroneIDLen {
		return false
	}
	for i, c := range []byte(id) {
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || c != '-' && c != '_' && c != '.') {
			return false
		}
	}
	return true
}
