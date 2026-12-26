// Amounts are whole cents and the tip is a percentage.

export function total(bill, tip) {
  if (!Number.isInteger(bill) || bill < 0 || !(tip >= 0 && tip <= 100)) {
    throw new RangeError("the bill or the tip is out of range");
  }
  return bill + Math.round((bill * tip) / 100);
}

export function money(cents) {
  return (cents / 100).toFixed(2);
}
