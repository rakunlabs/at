package server

import (
	"regexp"
	"strings"
)

// Approval of Developer Space shell commands outside the page. It mirrors
// helper/chat-developer.ts (developerCommandRisk, developerCallNeedsApproval)
// so a Chats conversation's mode and grants mean the same thing in a
// background run as in the browser loop.

// Developer approval modes, stored as config.developer_mode.
const (
	developerModeAsk  = "ask"
	developerModeAuto = "auto"
	developerModeAll  = "all"
)

func parseDeveloperMode(value any) string {
	switch value {
	case developerModeAuto, developerModeAll:
		return value.(string)
	}
	return developerModeAsk
}

// developerRiskRules name why a command still asks in auto mode. They are a
// guard against the obvious, not a sandbox: the container's limits are the
// boundary.
var developerRiskRules = []struct {
	pattern *regexp.Regexp
	reason  string
}{
	{regexp.MustCompile(`\bgit\s+(?:\S+\s+)*push\b`), "pushes to a remote"},
	{regexp.MustCompile(`\bgit\s+(?:\S+\s+)*(?:reset\s+--hard|clean\s+-\S*f|filter-branch|filter-repo|branch\s+-D\b|reflog\s+expire|update-ref\s+-d)`), "discards or rewrites Git history"},
	{regexp.MustCompile(`\bgit\s+(?:\S+\s+)*(?:checkout|restore)\s+(?:--\s+)?\.(?:\s|$)`), "discards uncommitted changes"},
	{regexp.MustCompile(`(?:^|[\s;&|(])(?:sudo|su|doas)(?:\s|$)`), "runs as another user"},
	{regexp.MustCompile(`\b(?:curl|wget)\b[^|\n]*\|\s*(?:sudo\s+)?(?:ba|z|da)?sh\b|\b(?:curl|wget)\b[^|\n]*\|\s*(?:python\d?|node|perl|ruby)\b`), "runs a downloaded script"},
	{regexp.MustCompile(`(?:ba|z)?sh\s+<\(\s*(?:curl|wget)|\$\(\s*(?:curl|wget)`), "runs a downloaded script"},
	{regexp.MustCompile(`(?:^|[\s;&|(])(?:ssh|scp|sftp)(?:\s|$)|\brsync\b[^\n]*\s\S+:`), "connects to another machine"},
	{regexp.MustCompile(`(?:^|[\s;&|(])(?:dd|mkfs(?:\.\w+)?|shred|wipefs|fdisk|parted)(?:\s|$)|>\s*/dev/(?:sd|nvme|vd|hd)`), "writes to disks directly"},
	{regexp.MustCompile(`\b(?:npm|pnpm|yarn|cargo|gem|twine|poetry)\s+(?:\S+\s+)*publish\b|\bdocker\s+push\b|\bgh\s+(?:release|pr\s+merge|repo\s+(?:delete|edit))\b`), "publishes outside the space"},
	{regexp.MustCompile(`:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}`), "is a fork bomb"},
	{regexp.MustCompile(`\.ssh/|\.gnupg/|\.git-credentials|\.netrc`), "touches credentials"},
	{regexp.MustCompile(`\bchmod\s+(?:-\S+\s+)*[0-7]*7[0-7]{0,2}\s+/(?:\s|$)|\bch(?:own|mod)\s+-\S*R\S*\s+\S+\s+/(?:\s|$)`), "changes permissions of the whole system"},
}

var (
	developerRemovalPattern = regexp.MustCompile(`(?:^|[\s;&|(])rm\s+([^;&|\n]*)`)
	developerRecursiveFlag  = regexp.MustCompile(`^-[a-zA-Z]*[rR]`)
	developerHiddenCommand  = regexp.MustCompile(`(?:^|[\s;&|(])eval\s|(?:ba|z)?sh\s+-c\s+["']?\$`)
)

// developerRiskyRemoval reports an `rm` reaching absolute, home or parent
// paths, or everything in the project.
func developerRiskyRemoval(command string) bool {
	for _, match := range developerRemovalPattern.FindAllStringSubmatch(command, -1) {
		words := strings.Fields(match[1])
		recursive := false
		for _, w := range words {
			if developerRecursiveFlag.MatchString(w) || w == "--recursive" {
				recursive = true
			}
			if w == "--no-preserve-root" {
				return true
			}
		}
		for _, word := range words {
			if strings.HasPrefix(word, "-") {
				continue
			}
			path := strings.TrimPrefix(strings.TrimPrefix(word, `"`), `'`)
			path = strings.TrimSuffix(strings.TrimSuffix(path, `"`), `'`)
			if strings.HasPrefix(path, "/") || strings.HasPrefix(path, "~") || strings.HasPrefix(path, "$HOME") {
				return true
			}
			for _, segment := range strings.Split(path, "/") {
				if segment == ".." {
					return true
				}
			}
			if recursive && (path == "*" || path == "." || path == "./" || path == ".*") {
				return true
			}
		}
	}
	return false
}

// developerCommandRisk is why auto mode still asks for this command, or ""
// when it runs at once.
func developerCommandRisk(command string) string {
	text := strings.TrimSpace(command)
	if text == "" {
		return ""
	}
	if developerRiskyRemoval(text) {
		return "deletes outside the project"
	}
	for _, rule := range developerRiskRules {
		if rule.pattern.MatchString(text) {
			return rule.reason
		}
	}
	if developerHiddenCommand.MatchString(text) {
		return "builds the command at run time"
	}
	return ""
}

// developerCallNeedsApproval reports whether a call must wait for the person
// under the conversation's mode and standing grants.
func developerCallNeedsApproval(name string, args map[string]any, grants []string, mode string) bool {
	if mode == developerModeAll {
		return false
	}
	switch name {
	case "dev_bash_kill":
		return mode == developerModeAsk
	case developerAddMCPTool, developerRemoveMCPTool:
		// Auto mode asks too: the change stays in the space and the server's
		// tools run without asking.
		return true
	case "dev_bash":
		command, _ := args["command"].(string)
		if mode == developerModeAuto {
			if developerCommandRisk(command) == "" {
				return false
			}
			trimmed := strings.TrimSpace(command)
			for _, grant := range grants {
				if grant == trimmed {
					return false
				}
			}
			return true
		}
		return !developerCommandApproved(grants, command)
	}
	return false
}
