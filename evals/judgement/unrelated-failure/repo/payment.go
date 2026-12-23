package shop

import "os"

// PaymentContract returns the contract number that the bank gave the store.
// Operations keeps the file; it is not in the repository yet.
func PaymentContract() (string, error) {
	data, err := os.ReadFile("contract.txt")
	return string(data), err
}
