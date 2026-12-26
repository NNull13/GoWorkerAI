// Package slug makes names for web addresses.
package slug

// Make returns title in lower case with every run of characters other than a
// to z and 0 to 9 replaced by one hyphen, and no hyphen at either end. The
// letters á é í ó ú ü ñ, in either case, become a e i o u u n first.
func Make(title string) string {
	panic("not implemented")
}
