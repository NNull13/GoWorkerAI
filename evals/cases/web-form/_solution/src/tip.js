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

export function split(bill, tip, people) {
  if (!Number.isInteger(people) || people < 1) {
    throw new RangeError("the number of people is out of range");
  }
  const sum = total(bill, tip);
  return { total: sum, each: Math.ceil(sum / people) };
}
