package triggers

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/textproto"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// MailSource is the manifest name of the mail trigger source.
const MailSource = "mail"

const (
	maxMailSenders = 20
	maxMailPerPoll = 50
	maxMailRange   = 5000
	maxMailHeader  = 128 << 10
	maxMailRead    = 256 << 10
	maxMailBody    = 16 << 10
	maxMailSubject = 512
	maxMailParts   = 50
	maxMailDepth   = 5
	mailPort       = "993"
	// checkTimeout is shorter than what a client of the daemon waits.
	checkTimeout = 10 * time.Second
	mailTimeout  = 20 * time.Second
	gmailServer  = "imap.gmail.com:" + mailPort
)

// ErrMailPassword reports that nobody gave the password of the mailbox yet.
var ErrMailPassword = errors.New("the mailbox has no password yet: edit the trigger in the window, or run goworker triggers password")

// ErrMailLogin reports that the mail server refused the address or password.
// It never carries the words of the server.
var ErrMailLogin = errors.New("the mail server refused the address or the password; providers such as Gmail need an app password")

// MailLogin says which folder to open and how to sign in to its server.
type MailLogin struct {
	Server, Address, Password, Folder string
}

// MailOpener opens a folder for reading only. It returns ErrMailLogin when the
// server refuses the address or the password.
type MailOpener func(ctx context.Context, login MailLogin) (MailFolder, error)

// MailFolder is an open mail folder. Nothing it does changes the mailbox.
type MailFolder interface {
	// Numbering returns the UIDVALIDITY of the folder and the UID that its next
	// mail will get. Neither is zero.
	Numbering() (validity, next uint32)
	// Between lists the UIDs of the mail numbered from first to last.
	Between(first, last uint32) ([]uint32, error)
	// Fetch reads up to limit bytes of a part of a mail: "HEADER", or "" for
	// all of it. It returns nil for a mail that is gone.
	Fetch(uid uint32, part string, limit int) ([]byte, error)
	// Sent reports whether the server filed the mail as sent by the account itself.
	Sent(uid uint32) (bool, error)
	Close()
}

// mailProvider is what the providers that take an app password need.
type mailProvider struct {
	domains          []string
	server, verifier string
}

var mailProviders = []mailProvider{
	{[]string{"gmail.com", "googlemail.com"}, gmailServer, "mx.google.com"},
	{[]string{"icloud.com", "me.com", "mac.com"}, "imap.mail.me.com:" + mailPort, "dmarc.icloud.com"},
}

// MailConfig names a mailbox and who can start tasks by writing to it.
type MailConfig struct {
	Address string   `json:"address" yaml:"address"`
	Server  string   `json:"server,omitempty" yaml:"server,omitempty"`
	Folder  string   `json:"folder,omitempty" yaml:"folder,omitempty"`
	From    []string `json:"from" yaml:"from"`
	// Verifier is the name that the mail server signs its checks of the
	// sender with, the first word of its Authentication-Results headers.
	Verifier string `json:"verifier,omitempty" yaml:"verifier,omitempty"`
}

// Equal reports whether both name the same mailbox and senders.
func (c MailConfig) Equal(other MailConfig) bool {
	return c.Address == other.Address && c.Server == other.Server && c.Folder == other.Folder &&
		c.Verifier == other.Verifier && slices.Equal(c.From, other.From)
}

// Mail reports the mail that arrives to a folder from the allowed senders. It
// only reads, and it only believes a sender that the mail server verified.
type Mail struct {
	config   MailConfig
	password string
	opener   MailOpener
}

// NewMail validates the mailbox and fills in what its provider needs.
func NewMail(config MailConfig) (*Mail, error) {
	config.From = slices.Clone(config.From)
	domain, err := mailDomain(config.Address)
	if err != nil {
		return nil, fmt.Errorf("address: %w", err)
	}
	for _, p := range mailProviders {
		if slices.Contains(p.domains, domain) && config.Server == "" {
			config.Server = p.server
		}
	}
	if config.Server == "" {
		return nil, errors.New("server must name the IMAP server of the mailbox")
	}
	host, port, err := net.SplitHostPort(config.Server)
	if err != nil {
		host, port = config.Server, mailPort
	}
	if !mailHost.MatchString(host) {
		return nil, errors.New("server must be a host name, with an optional port")
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return nil, errors.New("server has an invalid port")
	}
	config.Server = net.JoinHostPort(strings.ToLower(host), port)
	for _, p := range mailProviders {
		if p.server == config.Server && config.Verifier == "" {
			config.Verifier = p.verifier
		}
	}
	config.Verifier = strings.ToLower(config.Verifier)
	if !mailHost.MatchString(config.Verifier) {
		return nil, errors.New("verifier must be the name that starts the Authentication-Results headers of the mail server")
	}
	config.Folder = cmp.Or(config.Folder, "INBOX")
	if !printableASCII(config.Folder) || len(config.Folder) > 200 {
		return nil, errors.New("folder must have 1 to 200 characters without accents")
	}
	if len(config.From) == 0 || len(config.From) > maxMailSenders {
		return nil, fmt.Errorf("from must list 1 to %d allowed senders", maxMailSenders)
	}
	for i, sender := range config.From {
		if _, err := mailDomain(sender); err != nil {
			return nil, fmt.Errorf("from: %w", err)
		}
		config.From[i] = strings.ToLower(sender)
	}
	return &Mail{config: config}, nil
}

var mailHost = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

// mailDomain checks a bare address and returns its domain in lower case.
func mailDomain(address string) (string, error) {
	parsed, err := mail.ParseAddress(address)
	if err != nil || parsed.Address != address || !printableASCII(address) || len(address) > 254 {
		return "", fmt.Errorf("%q is not a mail address", Trunc(100, address))
	}
	return strings.ToLower(address[strings.LastIndexByte(address, '@')+1:]), nil
}

// Account names the mailbox and the server that its password is for.
func (m *Mail) Account() string {
	return strings.ToLower(m.config.Address) + " " + m.config.Server
}

// SourceKey identifies the folder, so changing it restarts the trigger from
// the newest mail that the new one has.
func (m *Mail) SourceKey() string {
	return MailSource + "/" + m.Account() + "/" + m.config.Folder
}

// WithPassword returns a copy that signs in with password.
func (m *Mail) WithPassword(password string) *Mail {
	copied := *m
	copied.password = password
	return &copied
}

// WithOpener returns a copy that reads the mailbox through opener.
func (m *Mail) WithOpener(opener MailOpener) *Mail {
	copied := *m
	copied.opener = opener
	return &copied
}

// Fields returns representative values for validating input templates.
func (m *Mail) Fields() map[string]any {
	return map[string]any{"subject": "Example subject", "body": "Example body", "from": m.config.From[0], "date": "2026-01-01T00:00:00Z"}
}

// Check signs in and opens the folder.
func (m *Mail) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	folder, err := m.open(ctx)
	if err == nil {
		folder.Close()
	}
	return err
}

func (m *Mail) open(ctx context.Context) (MailFolder, error) {
	if m.opener == nil {
		return nil, errors.New("no mail client is configured")
	}
	if m.password == "" {
		return nil, ErrMailPassword
	}
	password := m.password
	if m.config.Server == gmailServer {
		// Google shows an app password in groups of four letters.
		password = strings.ReplaceAll(password, " ", "")
	}
	if !printableASCII(password) {
		return nil, ErrMailLogin
	}
	return m.opener(ctx, MailLogin{Server: m.config.Server, Address: m.config.Address, Password: password, Folder: m.config.Folder})
}

// Poll returns the oldest mail after cursor from an allowed sender. The cursor
// is the UIDVALIDITY of the folder and the last UID handled; before the first
// one, or when the server numbers the folder again, it starts after the newest
// mail. Mail from anyone else is passed over by returning a newer cursor.
func (m *Mail) Poll(ctx context.Context, cursor string, _ time.Time) (Poll, error) {
	ctx, cancel := context.WithTimeout(ctx, mailTimeout)
	defer cancel()
	folder, err := m.open(ctx)
	if err != nil {
		return Poll{}, err
	}
	defer folder.Close()
	validity, next := folder.Numbering()
	known, last, ok := parseMailKey(cursor)
	if !ok || known != validity {
		return Poll{Cursor: mailKey(validity, next-1)}, nil
	}
	if last >= next-1 {
		return Poll{}, nil
	}
	newest := min(next-1, last+min(maxMailRange, next-1-last))
	uids, err := folder.Between(last+1, newest)
	if err != nil {
		return Poll{}, err
	}
	slices.Sort(uids)
	for _, uid := range uids[:min(len(uids), maxMailPerPoll)] {
		item, ok, err := m.read(folder, validity, uid)
		if err != nil && uid != uids[0] {
			// Keep what this poll examined, so a slow server cannot stop it for good.
			return Poll{Cursor: mailKey(validity, last)}, nil
		}
		if err != nil {
			return Poll{}, err
		}
		if ok {
			return Poll{Item: item}, nil
		}
		last = uid
	}
	if len(uids) <= maxMailPerPoll {
		last = newest
	}
	return Poll{Cursor: mailKey(validity, last)}, nil
}

// Resolve reads a pending mail again.
func (m *Mail) Resolve(ctx context.Context, key, _ string) (Item, error) {
	validity, uid, ok := parseMailKey(key)
	if !ok {
		return Item{}, errors.New("mail key is not a mail number")
	}
	ctx, cancel := context.WithTimeout(ctx, mailTimeout)
	defer cancel()
	folder, err := m.open(ctx)
	if err != nil {
		return Item{}, err
	}
	defer folder.Close()
	if current, _ := folder.Numbering(); current != validity {
		return Item{}, errors.New("the mail server numbered the folder again")
	}
	item, ok, err := m.read(folder, validity, uid)
	if err == nil && (!ok || item.Refused != "") {
		err = errors.New("the mail is gone or no longer qualifies")
	}
	return item, err
}

// Recent returns the last mail of the folder, newest first. Of the mail that
// the trigger does not accept it tells only the sender and the date.
func (m *Mail) Recent(ctx context.Context) ([]Item, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	folder, err := m.open(ctx)
	if err != nil {
		return nil, err
	}
	defer folder.Close()
	validity, next := folder.Numbering()
	if next == 1 {
		return nil, nil
	}
	uids, err := folder.Between(next-min(maxMailRange, next-1), next-1)
	if err != nil {
		return nil, err
	}
	slices.Sort(uids)
	slices.Reverse(uids)
	var items []Item
	for _, uid := range uids[:min(len(uids), MaxRecent)] {
		header, err := mailHeader(folder, uid)
		if err != nil {
			return nil, err
		}
		if header == nil {
			continue
		}
		item, ok, err := m.item(folder, validity, uid, header)
		if err != nil {
			return nil, err
		}
		if !ok {
			from, _ := mailSender(header)
			item = Item{Key: mailKey(validity, uid), By: from, At: mailDate(header), Refused: RefusedSender}
		}
		items = append(items, item)
	}
	return items, nil
}

// mailHeader reads the header of a mail. It is nil for one that is gone or that
// cannot be read.
func mailHeader(folder MailFolder, uid uint32) (mail.Header, error) {
	raw, err := folder.Fetch(uid, "HEADER", maxMailHeader)
	if err != nil || raw == nil {
		return nil, err
	}
	message, err := mail.ReadMessage(io.MultiReader(bytes.NewReader(raw), strings.NewReader("\r\n\r\n")))
	if err != nil {
		return nil, nil //nolint:nilerr // A mail that nobody can read is passed over.
	}
	return message.Header, nil
}

// read returns a mail of an allowed sender. ok is false for any other mail.
func (m *Mail) read(folder MailFolder, validity, uid uint32) (item Item, ok bool, err error) {
	header, err := mailHeader(folder, uid)
	if err != nil || header == nil {
		return Item{}, false, err
	}
	return m.item(folder, validity, uid, header)
}

func (m *Mail) item(folder MailFolder, validity, uid uint32, header mail.Header) (item Item, ok bool, err error) {
	sender, ok := mailSender(header)
	if !ok || !slices.Contains(m.config.From, sender) {
		return Item{}, false, nil
	}
	item = Item{Key: mailKey(validity, uid), By: sender, At: mailDate(header)}
	verified := verifiedSender(header, m.config.Verifier, sender)
	if !verified && m.config.Server == gmailServer && sender == strings.ToLower(m.config.Address) {
		// Gmail delivers what the account sends to itself without checking it.
		if verified, err = folder.Sent(uid); err != nil {
			return Item{}, false, err
		}
	}
	if !verified {
		item.Refused = RefusedVerification
		return item, true, nil
	}
	raw, err := folder.Fetch(uid, "", maxMailRead)
	if err != nil || raw == nil {
		return Item{}, false, err
	}
	subject, err := (&mime.WordDecoder{CharsetReader: charsetReader}).DecodeHeader(header.Get("Subject"))
	if err != nil {
		subject = header.Get("Subject")
	}
	date := ""
	if !item.At.IsZero() {
		date = item.At.Format(time.RFC3339)
	}
	item.Title = Trunc(maxMailSubject, strings.Join(strings.Fields(cleanText(subject)), " "))
	item.Fields = map[string]any{
		"subject": item.Title,
		"body":    Trunc(maxMailBody, mailText(raw)),
		"from":    sender, "date": date,
	}
	return item, true, nil
}

// mailDate is the date that the sender wrote, or the zero time.
func mailDate(header mail.Header) time.Time {
	at, err := header.Date()
	if err != nil {
		return time.Time{}
	}
	return at.UTC()
}

// mailSender returns the address of the sender. ok is false unless there is
// exactly one.
func mailSender(header mail.Header) (address string, ok bool) {
	from := header["From"]
	if len(from) != 1 {
		return "", false
	}
	list, err := (&mail.AddressParser{WordDecoder: &mime.WordDecoder{CharsetReader: charsetReader}}).ParseList(from[0])
	if err != nil || len(list) != 1 {
		return "", false
	}
	return strings.ToLower(list[0].Address), true
}

var (
	mailComment = regexp.MustCompile(`\([^()]*\)`)
	mailQuoted  = regexp.MustCompile(`"[a-z0-9+/=._-]*"`)
	mailResult  = regexp.MustCompile(`^(\w+)\s*=\s*(\w+)`)
)

// verifiedSender reports whether the mail server vouches for the domain of the
// sender. Anyone can write an Authentication-Results header, so only the
// topmost one with the name of the server counts: servers put their own above
// what the mail brought.
func verifiedSender(header mail.Header, verifier, sender string) bool {
	domain := sender[strings.LastIndexByte(sender, '@')+1:]
	for _, value := range header["Authentication-Results"] {
		value = strings.ToLower(value)
		name, results, _ := strings.Cut(value, ";")
		if words := strings.Fields(name); len(words) == 0 || words[0] != verifier {
			continue
		}
		results = mailQuoted.ReplaceAllString(results, "")
		if strings.ContainsAny(results, "\"\\") {
			// The address of the sender can carry quoted text, which could
			// end a comment and pass for a result of the server.
			return false
		}
		for stripped := ""; stripped != results; {
			stripped = results
			results = mailComment.ReplaceAllString(results, " ")
		}
		if strings.ContainsAny(results, "()") {
			return false
		}
		for _, result := range strings.Split(results, ";") {
			match := mailResult.FindStringSubmatch(strings.TrimSpace(result))
			if len(match) != 3 || match[2] != "pass" {
				continue
			}
			properties := strings.Fields(result)
			switch match[1] {
			case "dmarc":
				if slices.Contains(properties, "header.from="+domain) {
					return true
				}
			case "dkim":
				if slices.Contains(properties, "header.d="+domain) || slices.Contains(properties, "header.i=@"+domain) {
					return true
				}
			}
		}
		return false
	}
	return false
}

// mailText returns the plain text of a mail or, without one, what its HTML says.
func mailText(raw []byte) string {
	part := func(mediaType string) string {
		message, err := mail.ReadMessage(bytes.NewReader(raw))
		if err != nil {
			return ""
		}
		parts := maxMailParts
		return textPart(mediaType, textproto.MIMEHeader(message.Header), message.Body, maxMailDepth, &parts)
	}
	if text := strings.TrimSpace(part("text/plain")); text != "" {
		return text
	}
	return cleanText(htmlText(part("text/html")))
}

// textPart returns the first part of a media type that has text and is not an
// attachment. A part cut by the read limit keeps what was read.
func textPart(wanted string, header textproto.MIMEHeader, body io.Reader, depth int, parts *int) string {
	mediaType, params, err := mime.ParseMediaType(cmp.Or(header.Get("Content-Type"), "text/plain"))
	if err != nil {
		return ""
	}
	if disposition, _, _ := mime.ParseMediaType(header.Get("Content-Disposition")); disposition == "attachment" {
		return ""
	}
	if strings.HasPrefix(mediaType, "multipart/") {
		if depth == 0 || params["boundary"] == "" {
			return ""
		}
		reader := multipart.NewReader(body, params["boundary"])
		for ; *parts > 0; *parts-- {
			part, err := reader.NextRawPart()
			if err != nil {
				return ""
			}
			if text := textPart(wanted, part.Header, part, depth-1, parts); strings.TrimSpace(text) != "" {
				return text
			}
		}
		return ""
	}
	if mediaType != wanted {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(header.Get("Content-Transfer-Encoding"))) {
	case "base64":
		body = base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		body = quotedprintable.NewReader(body)
	}
	// An unknown character set still has its letters without accents.
	if decoded, err := charsetReader(params["charset"], body); err == nil {
		body = decoded
	}
	data, _ := io.ReadAll(io.LimitReader(body, maxMailRead))
	return cleanText(string(data))
}

// Letters and signs that these character sets have where Latin-1 has control
// characters or others. windows-1252 leaves five places without a character.
var (
	windows1252 = [32]rune{'€', '\uFFFD', '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', '\uFFFD', 'Ž', '\uFFFD',
		'\uFFFD', '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', '\uFFFD', 'ž', 'Ÿ'}
	latin9 = map[byte]rune{0xA4: '€', 0xA6: 'Š', 0xA8: 'š', 0xB4: 'Ž', 0xB8: 'ž', 0xBC: 'Œ', 0xBD: 'œ', 0xBE: 'Ÿ'}
)

// charsetReader reads the character sets that mail in our languages uses. Mail
// programs write windows-1252 and call it iso-8859-1, so both read alike.
func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(charset) {
	case "", "utf-8", "utf8", "us-ascii":
		return input, nil
	case "iso-8859-1", "latin1", "iso-8859-15", "windows-1252", "cp1252":
		data, err := io.ReadAll(io.LimitReader(input, maxMailRead))
		text := make([]rune, len(data))
		for i, b := range data {
			text[i] = rune(b)
			if b >= 0x80 && b < 0xA0 {
				text[i] = windows1252[b-0x80]
			} else if sign, ok := latin9[b]; ok && strings.EqualFold(charset, "iso-8859-15") {
				text[i] = sign
			}
		}
		if len(data) > 0 {
			err = nil
		}
		return strings.NewReader(string(text)), err
	default:
		return nil, fmt.Errorf("unsupported character set %q", Trunc(40, charset))
	}
}

// cleanText leaves valid text with plain line ends and no control characters.
func cleanText(text string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, "�"))
}

func mailKey(validity, uid uint32) string { return fmt.Sprintf("%d-%d", validity, uid) }

func parseMailKey(key string) (validity, uid uint32, ok bool) {
	first, second, _ := strings.Cut(key, "-")
	v, errV := strconv.ParseUint(first, 10, 32)
	u, errU := strconv.ParseUint(second, 10, 32)
	return uint32(v), uint32(u), errV == nil && errU == nil && v > 0
}

func printableASCII(text string) bool {
	return text != "" && strings.IndexFunc(text, func(r rune) bool { return r < ' ' || r > '~' }) < 0
}
