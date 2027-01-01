package server

import (
	"encoding/json"
	"errors"
	"strings"
)

// Limits of an MCP row's env map (the variables of a stdio server, the headers of an http or sse one). They
// sit far above any real row (a server takes a handful of variables; the longest legitimate value is a token
// or key of a few hundred bytes, a certificate bundle a few KiB) and exist so that a model-writable row
// cannot make the panel build an unbounded environment. Over a limit the row is refused with a fixed error:
// nothing is truncated and no key or value appears in the message.
const (
	maxMCPEnvEntries  = 256
	maxMCPEnvKeyLen   = 256
	maxMCPEnvValueLen = 32 * 1024
)

var (
	errMCPEnvTooMany = errors.New("MCP env has too many entries (limit 256)")
	errMCPEnvKeyLong = errors.New("MCP env has a name longer than 256 bytes")
	errMCPEnvValLong = errors.New("MCP env has a value longer than 32 KiB")
)

// checkMCPEnvLimitsMap applies the limits to an env map. Lengths are in bytes.
func checkMCPEnvLimitsMap(env map[string]string) error {
	if len(env) > maxMCPEnvEntries {
		return errMCPEnvTooMany
	}
	for k, v := range env {
		if len(k) > maxMCPEnvKeyLen {
			return errMCPEnvKeyLong
		}
		if len(v) > maxMCPEnvValueLen {
			return errMCPEnvValLong
		}
	}
	return nil
}

// checkMCPEnvLimits applies the limits to the stored JSON of a row, for every transport. A body that is not
// an object is left to checkMCPEnvKeys and the other checks.
func checkMCPEnvLimits(env json.RawMessage) error {
	if t := strings.TrimSpace(string(env)); t == "" || t == "null" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(env, &m); err != nil {
		return nil
	}
	flat := make(map[string]string, len(m))
	for k, v := range m {
		s, _ := v.(string)
		flat[k] = s
	}
	return checkMCPEnvLimitsMap(flat)
}
