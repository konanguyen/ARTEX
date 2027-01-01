package server

import (
	"fmt"
	"path/filepath"
	"strings"
)

// The package-runner guard of the stdio MCP spawn (#842). A runner such as `npx pkg` resolves the
// package against the registry when it starts and runs whatever version the registry serves, so a
// row that names a runner would run code nobody pinned. The image ships its MCP servers installed
// (the browser MCP is /usr/bin/playwright-mcp); a runner may still start a package that is already
// installed or cached, but never download one.
//
// npm is held offline through its configuration in the environment of the child. A command-line
// flag outranks the environment, and npm expands abbreviated flags, so the flags npm itself parses
// are an allow-list. The row's own npm_config_* variables are refused for the same reason. The
// runners whose offline mode is not verified here (pnpm dlx, yarn dlx, bunx, bun x) are refused.

// browserMCPCommand is the image's pinned Playwright MCP binary, the command of the seeded row.
const browserMCPCommand = "/usr/local/bin/playwright-mcp"

// npmOfflineEnv is what every npm and npx child gets. Both spellings are set so that neither an
// inherited upper-case variable nor a lower-case one can disagree with it.
var npmOfflineEnv = map[string]string{
	"npm_config_offline":         "true",
	"NPM_CONFIG_OFFLINE":         "true",
	"npm_config_update_notifier": "false",
	"NPM_CONFIG_UPDATE_NOTIFIER": "false",
}

// npmFlagsAllowed are the flags npx and npm exec may carry before the package. None changes
// where or whether npm fetches. Flags with a value are listed in npmFlagsWithValue.
var npmFlagsAllowed = map[string]bool{
	"-y": true, "--yes": true, "--no": true, "--no-yes": true,
	"-q": true, "--quiet": true, "--silent": true,
}

var npmFlagsWithValue = map[string]bool{"-p": true, "--package": true}

// runnerKind classifies a stdio command by its program name.
func runnerKind(command string, args []string) string {
	base := filepath.Base(command)
	switch base {
	case "npx", "npm":
		return base
	case "pnpx", "bunx":
		return "refused"
	case "pnpm", "yarn", "yarnpkg", "bun":
		if sub := firstPositional(args); sub == "dlx" || sub == "x" || sub == "create" {
			return "refused"
		}
	}
	return ""
}

func firstPositional(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

// guardPackageRunner returns the environment the stdio server starts with, or an error that says
// why the row may not start. Commands that are not package runners pass unchanged.
func guardPackageRunner(command string, args []string, env map[string]string) (map[string]string, error) {
	if err := checkMCPEnvLimitsMap(env); err != nil {
		return nil, err
	}
	kind := runnerKind(command, args)
	switch kind {
	case "":
		return env, nil
	case "refused":
		return nil, fmt.Errorf("stdio MCP command %s downloads packages at start and cannot be held offline; install the server in the image and use its binary as the command (the browser MCP is %s)", filepath.Base(command), browserMCPCommand)
	}
	for k := range env {
		if strings.HasPrefix(strings.ToLower(k), "npm_config_") {
			return nil, fmt.Errorf("stdio MCP command %s: the variable %s would change npm's configuration and is refused (npm runs offline)", kind, k)
		}
	}
	if err := checkNPMFlags(kind, args); err != nil {
		return nil, err
	}
	out := make(map[string]string)
	for k, v := range env {
		out[k] = v
	}
	for k, v := range npmOfflineEnv {
		out[k] = v
	}
	return out, nil
}

// checkNPMFlags checks the flags npm parses itself. npx stops at the package: what follows is the
// package's own command line. npm parses its flags up to "--" wherever they stand.
func checkNPMFlags(kind string, args []string) error {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return nil
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			if kind == "npx" {
				return nil
			}
			continue
		}
		name, _, hasValue := strings.Cut(a, "=")
		switch {
		case npmFlagsAllowed[a]:
		case npmFlagsWithValue[name]:
			if !hasValue {
				i++ // the value is the next argument
			}
		default:
			return fmt.Errorf("stdio MCP command %s: the flag %s is refused before the package (npm runs offline and only -y, --yes, --no, -q, --quiet, --silent, -p and --package are allowed)", kind, name)
		}
	}
	return nil
}

// legacyBrowserMCPArgs are the arguments the browser MCP was seeded with before #988, as
// `npx @playwright/mcp --headless`. Upgraded databases keep that row (the seed never overwrites a row,
// and the frozen upgrade fixtures stay unchanged: owner decision on #988, option B).
var legacyBrowserMCPArgs = []string{"@playwright/mcp", "--headless"}

// mapLegacyBrowserMCP starts the old seeded row as the image's pinned binary. Only that exact row is
// mapped: command npx, the seeded arguments, and at most the --proxy-server/--proxy-bypass flags that
// syncBrowserMCPProxy appends after them; no npm_config_* variable. Anything else is not the seed and
// stays under the guard.
func mapLegacyBrowserMCP(command string, args []string, env map[string]string) (string, []string, bool) {
	if command != "npx" || len(args) < len(legacyBrowserMCPArgs) {
		return command, args, false
	}
	for i, a := range legacyBrowserMCPArgs {
		if args[i] != a {
			return command, args, false
		}
	}
	rest := args[len(legacyBrowserMCPArgs):]
	if len(stripProxyArgs(rest)) != 0 {
		return command, args, false
	}
	for k := range env {
		if strings.HasPrefix(strings.ToLower(k), "npm_config_") {
			return command, args, false
		}
	}
	return browserMCPCommand, append([]string{"--headless"}, rest...), true
}

// runnerSpawnHint explains a failed start of a runner: offline, npm cannot fetch a package that is
// neither installed nor cached.
func runnerSpawnHint(command string, args []string, err error) error {
	if k := runnerKind(command, args); k == "npx" || k == "npm" {
		return fmt.Errorf("%w (npm runs offline for MCP servers: a package that is not installed cannot be downloaded at start; set the command to the installed binary, e.g. %s for the browser MCP)", err, browserMCPCommand)
	}
	return err
}
