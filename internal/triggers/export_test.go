package triggers

// Limits that the tests of the mail source read from outside the package, where
// they can use the IMAP client.
const (
	MailTimeout    = mailTimeout
	MaxMailPerPoll = maxMailPerPoll
	MaxMailBody    = maxMailBody
)
