import { money, total } from "./tip.js";

const form = document.querySelector("#tip-form");
const output = document.querySelector("#total");

function show() {
  const bill = Math.round(Number(form.elements.bill.value) * 100);
  try {
    output.textContent = money(total(bill, Number(form.elements.tip.value)));
  } catch {
    output.textContent = "-";
  }
}

form.addEventListener("input", show);
show();
