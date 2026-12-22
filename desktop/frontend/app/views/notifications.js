"use strict";

// The switches live in this window's storage. The desktop backend sends the
// notifications, so it is told the switches and the language on load and on change.
const notifyKey = "goworker.notify";
let notifyChoice = GoWorkerLogic.notifyPrefs(storedNotifyChoice());

function storedNotifyChoice() {
  try {
    return localStorage.getItem(notifyKey);
  } catch {
    return null;
  }
}

function sendNotifyPrefs() {
  // A failure leaves the backend on its defaults; the next change sends them again.
  void request("/notifications/settings", post(JSON.stringify({ lang: language, ...notifyChoice }))).catch(() => {});
}

function initNotificationSettings() {
  for (const input of document.querySelectorAll("[data-notify]")) {
    input.checked = notifyChoice[input.dataset.notify];
    input.addEventListener("change", () => {
      notifyChoice = { ...notifyChoice, [input.dataset.notify]: input.checked };
      try {
        localStorage.setItem(notifyKey, JSON.stringify(notifyChoice));
      } catch {
        // Storage can be unavailable; the choice then lasts until the window closes.
      }
      sendNotifyPrefs();
    });
  }
  onLanguageChange(sendNotifyPrefs);
  sendNotifyPrefs();
}
