package server

import "strings"

// quoteCmdArg quotes one argument for a cmd.exe /d /s /c command line.
//
// cmd.exe does not use the MSVCRT backslash-escaping rules when it parses the
// command string, but the program started by a .cmd/.bat wrapper (node.exe,
// pi.cmd's target, ...) does. We wrap arguments that whitespace or cmd.exe
// metacharacters could split/interpret, escape embedded quotes using the
// CommandLineToArgvW rule (2*n+1 backslashes before a quote), and double
// trailing backslashes before the closing quote.
func quoteCmdArg(arg string) string {
	if arg == "" {
		return `""`
	}
	if !strings.ContainsAny(arg, " \t\n\v\"&|<>^()%") {
		return arg
	}
	var b strings.Builder
	b.Grow(len(arg) + 2)
	b.WriteByte('"')
	backslashes := 0
	for i := 0; i < len(arg); i++ {
		c := arg[i]
		if c == '\\' {
			backslashes++
			continue
		}
		if c == '"' {
			b.WriteString(strings.Repeat(`\`, backslashes*2+1))
			b.WriteByte('"')
			backslashes = 0
			continue
		}
		if backslashes > 0 {
			b.WriteString(strings.Repeat(`\`, backslashes))
			backslashes = 0
		}
		b.WriteByte(c)
	}
	if backslashes > 0 {
		// Backslashes immediately before the closing quote must be doubled so
		// they are not consumed as an escape for that quote.
		b.WriteString(strings.Repeat(`\`, backslashes*2))
	}
	b.WriteByte('"')
	return b.String()
}

// cmdExeCommandString builds the single command-string argument after
// `cmd.exe /d /s /c`. The whole string is wrapped in one extra pair of quotes
// because /s strips the first and last quote; without that wrapping a .cmd path
// containing spaces (for example C:\Program Files\nodejs\pi.cmd) gets split.
func cmdExeCommandString(name string, args []string) string {
	command := quoteCmdArg(name)
	for _, arg := range args {
		command += " " + quoteCmdArg(arg)
	}
	return `"` + command + `"`
}

// buildCmdExeCommandLine returns the raw CreateProcess command line used via
// syscall.SysProcAttr.CmdLine. Passing this as a normal Go argv would let
// os/exec escape the embedded quotes for CommandLineToArgvW (backslash form),
// which cmd.exe does not understand.
func buildCmdExeCommandLine(name string, args []string) string {
	return "cmd.exe /d /s /c " + cmdExeCommandString(name, args)
}
