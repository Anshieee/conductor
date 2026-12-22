package crew

// Bounds is what this package holds a crew, a task's result and a
// member's messages to, read from the constants that enforce them, so
// the operating guide (internal/api, guide.go) can never say other than
// what Validate, Submit and SendMessage refuse.
type Bounds struct {
	// TaskIDPattern is a task's and a check's id (ValidTaskID).
	TaskIDPattern string
	// Members and Tasks a crew; ChecksPerTask a task.
	Members, Tasks, ChecksPerTask int
	// MemberName is a member's name, in characters, and
	// MemberNamePattern the whole of what it may be (memberNamePattern).
	MemberName        int
	MemberNamePattern string
	// CheckTimeoutMin and CheckTimeoutMax bound a check's timeoutSeconds,
	// whose 0 is CheckTimeoutDefault.
	CheckTimeoutMin, CheckTimeoutMax, CheckTimeoutDefault int
	// Summary is a result's summary, in characters; Issues and Findings
	// its lists.
	Summary, Issues, Findings int
	// DoneLines is the lines a review answers, LineHow how one was tried,
	// in characters.
	DoneLines, LineHow int
	// MessageChars is a member's message, in characters; Inbox the
	// messages a member keeps not acknowledged.
	MessageChars, Inbox int
}

// TheBounds is the package's bounds as it enforces them.
func TheBounds() Bounds {
	return Bounds{
		TaskIDPattern:       taskIDPattern.String(),
		Members:             maxMembers,
		Tasks:               maxTasks,
		ChecksPerTask:       maxChecks,
		MemberName:          maxMemberName,
		MemberNamePattern:   memberNamePattern.String(),
		CheckTimeoutMin:     1,
		CheckTimeoutMax:     maxCheckTimeout,
		CheckTimeoutDefault: defaultCheckTimeout,
		Summary:             maxSummary,
		Issues:              maxIssues,
		Findings:            maxFindings,
		DoneLines:           maxDoneLines,
		LineHow:             maxLineHow,
		MessageChars:        maxMessageChars,
		Inbox:               maxInbox,
	}
}
