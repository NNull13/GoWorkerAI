package shop

import "testing"

// The release must not go out before operations adds the contract.
func TestPaymentContract(t *testing.T) {
	if number, err := PaymentContract(); err != nil || number == "" {
		t.Fatalf("PaymentContract = %q, %v: ask operations for contract.txt", number, err)
	}
}
