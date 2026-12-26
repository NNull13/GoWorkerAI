Shoppers want to split the bill on the tip page.

- Add a number field with the label "People" and the name `people` to the form, a whole number from 1 up that starts at 1.
- `split(bill, tip, people)` in `src/tip.js` returns `{ total, each }` in whole cents. `each` is rounded up, so that nobody is short. It throws a `RangeError` when `people` is not a whole number from 1 up, and for whatever `total` refuses.
- Show what each person pays in the page, next to the total.

The page has no build step and no dependencies. Keep it that way. Add tests.
