import { money, split } from "./tip.js";

const form = document.querySelector("#tip-form");
const totalOutput = document.querySelector("#total");
const eachOutput = document.querySelector("#each");

function show() {
  const { bill, tip, people } = form.elements;
  try {
    const result = split(Math.round(Number(bill.value) * 100), Number(tip.value), Number(people.value));
    totalOutput.textContent = money(result.total);
    eachOutput.textContent = money(result.each);
  } catch {
    totalOutput.textContent = "-";
    eachOutput.textContent = "-";
  }
}

form.addEventListener("input", show);
show();
