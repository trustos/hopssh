package client

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The macOS system service writes one log file for ever (28 MB seen).
// newsyslog, which macOS runs every hour, rotates it by a rule of ours, and
// the agent moves on to the new file by itself (log_rotate_darwin.go).

// agentLogPath is the system service's log (buildLaunchdPlist).
const agentLogPath = "/var/log/hop-agent.log"

// rotationRuleMark is the first line of our rule file, and how uninstall
// tells it from one the user wrote.
const rotationRuleMark = "# Written by hop-agent; `hop-agent uninstall` removes this file."

// logRotation is where newsyslog reads its rules, and what ours says.
type logRotation struct {
	conf  string // the main file
	dir   string // *.conf in it are read too
	log   string
	owner string // of the log and the rotated files
}

var systemLogRotation = logRotation{
	conf:  "/etc/newsyslog.conf",
	dir:   "/etc/newsyslog.d",
	log:   agentLogPath,
	owner: "root:wheel",
}

func (l logRotation) path() string { return filepath.Join(l.dir, "com.hopssh.agent.conf") }

// rule rotates at 50 MB (51200 KB) and keeps 3 old files: newsyslog keeps one
// more than the count, .0 to .2 for 2.
//
// N: no process is signaled. Without it and without a pid file, syslogd is;
// with one, the agent would be, and the SIGHUP would end it. Not J or Z: the
// agent writes to the renamed file until it notices, and those lines would
// be lost when newsyslog compresses it at once.
func (l logRotation) rule() string {
	return rotationRuleMark + "\n" +
		"# logfilename\t[owner:group]\tmode\tcount\tsize\twhen\tflags\n" +
		l.log + "\t" + l.owner + "\t644\t2\t51200\t*\tN\n"
}

// install writes the rule and returns its path, or "" when the log has a rule
// already, whoever wrote it.
func (l logRotation) install() (string, error) {
	files, _ := filepath.Glob(filepath.Join(l.dir, "*.conf"))
	for _, f := range append(files, l.conf) {
		b, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err // it may hold a rule for the log
		}
		if rotates(string(b), l.log) {
			return "", nil
		}
	}
	// O_EXCL: a file of that name without a rule (one the user commented out)
	// stays as it is.
	f, err := os.OpenFile(l.path(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(l.rule())
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(l.path())
		return "", err
	}
	return l.path(), nil
}

// rotates reports whether a newsyslog config has a rule for the log. The name
// may be a pattern (flag G); one without the flag counts too, which at worst
// leaves the log to the user who wrote it.
func rotates(conf, logPath string) bool {
	plain := func(p string) string { return strings.TrimPrefix(filepath.Clean(p), "/private") }
	for _, line := range strings.Split(conf, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if ok, _ := filepath.Match(plain(f[0]), plain(logPath)); ok || plain(f[0]) == plain(logPath) {
			return true
		}
	}
	return false
}

// ours reports whether the rule file is there and written by hop-agent.
func (l logRotation) ours() bool {
	b, err := os.ReadFile(l.path())
	return err == nil && bytes.HasPrefix(b, []byte(rotationRuleMark+"\n"))
}
