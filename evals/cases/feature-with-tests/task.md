Add quantity discounts to the cart.

- A line with 10 or more units of one item gets 5% off that line, and one with 50 or more gets 12% off.
- Quantities of the same SKU count together, also when they were added in several lines.
- Prices are whole cents. Round the discount of each SKU down to a whole cent.
- Add `func (c *Cart) Discount() int64`, which returns the total discount in cents. `Total` must return the price after it. `Subtotal` keeps returning the price before it.

Include tests for the new behavior.
