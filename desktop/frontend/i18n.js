"use strict";

// Keep every catalog entry on one line as `"dotted.key": "text",`. A Go test
// parses this file and checks that both languages define the same keys.
const messages = {
  en: {
    "doc.title": "GoWorkerAI",
    "lang.group": "Language",
    "lang.use_en": "Use English",
    "lang.use_es": "Use Spanish",
    "header.live": "Live",
    "header.daemon": "Daemon",
    "overview.title": "Worker hub",
    "overview.snapshot": "Snapshot · ",
    "load.connecting": "Connecting to the daemon…",
    "hub.state": "Hub state",
    "hub.paused": "Paused",
    "hub.unpaused": "Unpaused",
    "hub.resume": "Resume hub",
    "hub.resumed": "Hub resumed.",
    "hub.no_config": "No active configuration",
    "worker.slot": "Worker slot",
    "worker.occupied": "{used} / 1 occupied",
    "worker.idle": "Worker idle",
    "queue.stat": "FIFO queue",
    "queue.waiting": "{count} waiting",
    "queue.next": "{id} is next",
    "queue.empty_note": "Queue empty",
    "approvals.stat": "Pending approvals",
    "approvals.requests.one": "{count} request",
    "approvals.requests.other": "{count} requests",
    "approvals.no_decisions": "No pending decisions",
    "submit.title": "Submit work",
    "submit.empty": "Publish a configuration to submit work.",
    "submit.workflow": "Workflow",
    "submit.project": "Project",
    "submit.key": "Idempotency key (optional)",
    "submit.button": "Submit task",
    "submit.field_required": "{name} (required)",
    "submit.choose": "Choose a value",
    "submit.unset": "Leave unset",
    "submit.max_bytes": "Up to {count} UTF-8 bytes",
    "submit.deduplicated": "Existing task {id}.",
    "submit.submitted": "Submitted {id}.",
    "submit.at": "at {path}",
    "input.too_long": "Use at most {count} UTF-8 bytes.",
    "input.integer": "Enter a signed 64-bit integer.",
    "input.unsupported": "Unsupported workflow field.",
    "queue.heading": "Task queue",
    "queue.count.one": "{count} task · FIFO order",
    "queue.count.other": "{count} tasks · FIFO order",
    "queue.empty": "No tasks in this snapshot.",
    "inbox.heading": "Approval inbox",
    "inbox.empty": "No pending approvals.",
    "inbox.expires": "Expires ",
    "task.cancel": "Cancel task",
    "task.cancel_requested": "Cancellation requested for {id}.",
    "task.workflow": "Workflow",
    "task.step_index": "Step index",
    "task.config_revision": "Config revision",
    "task.reason": "Reason: {reason}",
    "task.delivered_branch": "Delivered branch",
    "task.copy_checkout": "Copy checkout command",
    "task.checkout_copied": "Checkout command copied.",
    "task.selected": "Selected {id}: {title}",
    "transcript.heading": "Agent transcript",
    "transcript.empty": "No agent output yet.",
    "transcript.message": "Message",
    "transcript.tool_call": "Tool call",
    "transcript.tool_result": "Tool result",
    "transcript.file_change": "File change",
    "transcript.usage": "Usage",
    "transcript.error": "Error",
    "transcript.truncated": "Output truncated",
    "events.summary": "Event timeline",
    "events.count.one": "{count} event",
    "events.count.other": "{count} events",
    "events.empty": "No events recorded for this task.",
    "events.index": "Event #{seq} · step {step}",
    "events.step_completed": "Step completed",
    "events.approval_approved": "Approval approved",
    "events.approval_rejected": "Approval rejected",
    "events.approval_expired": "Approval expired",
    "events.approval_cancelled": "Approval cancelled",
    "events.approval_superseded": "Approval superseded",
    "events.approval_changes_requested": "Changes requested",
    "events.config_published": "Configuration published",
    "events.hub_paused": "Hub paused",
    "events.hub_resumed": "Hub resumed",
    "approvals.heading": "Approval",
    "approvals.none": "No pending approval for this task.",
    "approvals.expires": "Expires",
    "approvals.step": "Step",
    "approvals.hash": "Subject hash",
    "approvals.policy": "Policy revision",
    "approvals.snapshot": "Workspace snapshot",
    "approvals.attempt": "Attempt",
    "approvals.subject": "Subject details (bound to decision)",
    "approvals.reason_label": "Decision reason (required to reject)",
    "approvals.reason_placeholder": "Optional for approve, required for reject",
    "approvals.approve": "Approve",
    "approvals.reject": "Reject",
    "approvals.approved": "Approved {id}.",
    "approvals.rejected": "Rejected {id}.",
    "review.loading": "Loading review…",
    "review.diff": "Workspace diff",
    "review.diff_unavailable": "Diff artifact unavailable.",
    "review.no_changes": "No file changes.",
    "review.changed_files": "Changed files",
    "review.checks": "Checks",
    "review.no_checks": "No check result available.",
    "review.summary": "Agent summary",
    "review.no_summary": "No agent message recorded.",
    "review.report": "Report",
    "review.log": "Log",
    "review.snapshot": "Snapshot",
    "check.passed": "Passed",
    "check.failed": "Failed",
    "check.output_unavailable": "Step output is unavailable.",
    "check.output_truncated": "Showing the end of the output.",
    "usage.unavailable": "Usage unavailable",
    "usage.input": "Input",
    "usage.output": "Output",
    "usage.cached": "Cached",
    "usage.reasoning": "Reasoning",
    "action.retry": "Retry",
    "status.queued": "Queued",
    "status.running": "Running",
    "status.cancelling": "Cancelling",
    "status.awaiting_approval": "Awaiting approval",
    "status.ready": "Ready",
    "status.succeeded": "Succeeded",
    "status.failed": "Failed",
    "status.cancelled": "Cancelled",
    "status.interrupted": "Interrupted",
    "status.paused_quota": "Paused: usage limit",
    "status.pending": "Pending",
    "status.approved": "Approved",
    "status.rejected": "Rejected",
    "status.expired": "Expired",
    "status.superseded": "Superseded",
    "status.changes_requested": "Changes requested",
    "errors.EVIDENCE_CHANGED": "The workspace evidence or subject hash changed. Refresh and review before deciding again.",
    "errors.POLICY_CHANGED": "Execution authority changed, so this approval was superseded.",
    "errors.REASON_REQUIRED": "Enter a reason before rejecting an approval.",
    "errors.NOT_FOUND": "The requested task or approval could not be found.",
    "errors.CONFLICT": "This action conflicts with the current task or approval state.",
    "errors.REVISION_CONFLICT": "The active configuration revision changed. Refresh and try again.",
    "errors.AUTHORITY_CONFIRMATION": "The new configuration changes execution authority and requires confirmation.",
    "errors.IDEMPOTENCY_CONFLICT": "The idempotency key already belongs to a different request.",
    "errors.INVALID_REQUEST": "The request payload was rejected as invalid.",
    "errors.NO_ACTIVE_CONFIG": "No active configuration is published on the hub.",
    "errors.CONFIG_INVALID": "The configuration failed validation.",
    "errors.INPUT_INVALID": "The task inputs failed validation.",
    "errors.EXPECT_REQUIRED": "Provide the expected revision before publishing.",
    "errors.INTERNAL": "The hub reported an internal error.",
    "errors.DAEMON_UNAVAILABLE": "The daemon is not reachable.",
    "errors.CLIPBOARD_UNAVAILABLE": "Could not copy the checkout command.",
    "errors.action_failed": "Action failed (HTTP {status}).",
    "errors.backend_unreachable": "Could not reach the desktop backend.",
    "errors.review_failed": "Could not load the review.",
    "errors.failed_step": "Could not load the failed step."
  },
  es: {
    "doc.title": "GoWorkerAI",
    "lang.group": "Idioma",
    "lang.use_en": "Usar inglés",
    "lang.use_es": "Usar español",
    "header.live": "En vivo",
    "header.daemon": "Daemon",
    "overview.title": "Centro de trabajo",
    "overview.snapshot": "Instantánea · ",
    "load.connecting": "Conectando con el daemon…",
    "hub.state": "Estado del hub",
    "hub.paused": "En pausa",
    "hub.unpaused": "Activo",
    "hub.resume": "Reanudar hub",
    "hub.resumed": "Hub reanudado.",
    "hub.no_config": "Sin configuración activa",
    "worker.slot": "Ranura del worker",
    "worker.occupied": "{used} / 1 ocupada",
    "worker.idle": "Worker libre",
    "queue.stat": "Cola FIFO",
    "queue.waiting": "{count} en espera",
    "queue.next": "{id} es la siguiente",
    "queue.empty_note": "Cola vacía",
    "approvals.stat": "Aprobaciones pendientes",
    "approvals.requests.one": "{count} solicitud",
    "approvals.requests.other": "{count} solicitudes",
    "approvals.no_decisions": "Sin decisiones pendientes",
    "submit.title": "Enviar trabajo",
    "submit.empty": "Publica una configuración para enviar trabajo.",
    "submit.workflow": "Flujo de trabajo",
    "submit.project": "Proyecto",
    "submit.key": "Clave de idempotencia (opcional)",
    "submit.button": "Enviar tarea",
    "submit.field_required": "{name} (obligatorio)",
    "submit.choose": "Elige un valor",
    "submit.unset": "Dejar sin definir",
    "submit.max_bytes": "Hasta {count} bytes UTF-8",
    "submit.deduplicated": "Tarea existente {id}.",
    "submit.submitted": "Tarea {id} enviada.",
    "submit.at": "en {path}",
    "input.too_long": "Usa como máximo {count} bytes UTF-8.",
    "input.integer": "Introduce un entero de 64 bits con signo.",
    "input.unsupported": "Campo de flujo de trabajo no compatible.",
    "queue.heading": "Tareas en cola",
    "queue.count.one": "{count} tarea · orden FIFO",
    "queue.count.other": "{count} tareas · orden FIFO",
    "queue.empty": "No hay tareas en esta instantánea.",
    "inbox.heading": "Bandeja de aprobaciones",
    "inbox.empty": "Sin aprobaciones pendientes.",
    "inbox.expires": "Caduca ",
    "task.cancel": "Cancelar tarea",
    "task.cancel_requested": "Cancelación solicitada para {id}.",
    "task.workflow": "Flujo de trabajo",
    "task.step_index": "Índice del paso",
    "task.config_revision": "Revisión de la configuración",
    "task.reason": "Motivo: {reason}",
    "task.delivered_branch": "Rama entregada",
    "task.copy_checkout": "Copiar comando de checkout",
    "task.checkout_copied": "Comando de checkout copiado.",
    "task.selected": "Seleccionada {id}: {title}",
    "transcript.heading": "Transcripción del agente",
    "transcript.empty": "Aún no hay salida del agente.",
    "transcript.message": "Mensaje",
    "transcript.tool_call": "Llamada a herramienta",
    "transcript.tool_result": "Resultado de herramienta",
    "transcript.file_change": "Cambio de archivo",
    "transcript.usage": "Uso",
    "transcript.error": "Error",
    "transcript.truncated": "Salida truncada",
    "events.summary": "Cronología de eventos",
    "events.count.one": "{count} evento",
    "events.count.other": "{count} eventos",
    "events.empty": "No hay eventos registrados para esta tarea.",
    "events.index": "Evento n.º {seq} · paso {step}",
    "events.step_completed": "Paso completado",
    "events.approval_approved": "Aprobación concedida",
    "events.approval_rejected": "Aprobación rechazada",
    "events.approval_expired": "Aprobación caducada",
    "events.approval_cancelled": "Aprobación cancelada",
    "events.approval_superseded": "Aprobación sustituida",
    "events.approval_changes_requested": "Cambios solicitados",
    "events.config_published": "Configuración publicada",
    "events.hub_paused": "Hub en pausa",
    "events.hub_resumed": "Hub reanudado",
    "approvals.heading": "Aprobación",
    "approvals.none": "No hay ninguna aprobación pendiente para esta tarea.",
    "approvals.expires": "Caduca",
    "approvals.step": "Paso",
    "approvals.hash": "Hash del sujeto",
    "approvals.policy": "Revisión de la política",
    "approvals.snapshot": "Instantánea del espacio de trabajo",
    "approvals.attempt": "Intento",
    "approvals.subject": "Detalles del sujeto (vinculados a la decisión)",
    "approvals.reason_label": "Motivo de la decisión (obligatorio para rechazar)",
    "approvals.reason_placeholder": "Opcional al aprobar, obligatorio al rechazar",
    "approvals.approve": "Aprobar",
    "approvals.reject": "Rechazar",
    "approvals.approved": "{id} aprobada.",
    "approvals.rejected": "{id} rechazada.",
    "review.loading": "Cargando la revisión…",
    "review.diff": "Diff del espacio de trabajo",
    "review.diff_unavailable": "El artefacto del diff no está disponible.",
    "review.no_changes": "Sin cambios en archivos.",
    "review.changed_files": "Archivos modificados",
    "review.checks": "Comprobaciones",
    "review.no_checks": "No hay resultado de comprobaciones.",
    "review.summary": "Resumen del agente",
    "review.no_summary": "No se registró ningún mensaje del agente.",
    "review.report": "Informe",
    "review.log": "Registro",
    "review.snapshot": "Instantánea",
    "check.passed": "Superada",
    "check.failed": "Fallida",
    "check.output_unavailable": "La salida del paso no está disponible.",
    "check.output_truncated": "Se muestra el final de la salida.",
    "usage.unavailable": "Uso no disponible",
    "usage.input": "Entrada",
    "usage.output": "Salida",
    "usage.cached": "En caché",
    "usage.reasoning": "Razonamiento",
    "action.retry": "Reintentar",
    "status.queued": "En cola",
    "status.running": "En ejecución",
    "status.cancelling": "Cancelando",
    "status.awaiting_approval": "Esperando aprobación",
    "status.ready": "Lista",
    "status.succeeded": "Completada",
    "status.failed": "Fallida",
    "status.cancelled": "Cancelada",
    "status.interrupted": "Interrumpida",
    "status.paused_quota": "En pausa: límite de uso",
    "status.pending": "Pendiente",
    "status.approved": "Aprobada",
    "status.rejected": "Rechazada",
    "status.expired": "Caducada",
    "status.superseded": "Sustituida",
    "status.changes_requested": "Cambios solicitados",
    "errors.EVIDENCE_CHANGED": "Cambió la evidencia del espacio de trabajo o el hash del sujeto. Actualiza y revisa antes de decidir de nuevo.",
    "errors.POLICY_CHANGED": "Cambió la autoridad de ejecución, por lo que esta aprobación fue sustituida.",
    "errors.REASON_REQUIRED": "Escribe un motivo antes de rechazar una aprobación.",
    "errors.NOT_FOUND": "No se encontró la tarea o la aprobación solicitada.",
    "errors.CONFLICT": "Esta acción entra en conflicto con el estado actual de la tarea o la aprobación.",
    "errors.REVISION_CONFLICT": "Cambió la revisión de la configuración activa. Actualiza e inténtalo de nuevo.",
    "errors.AUTHORITY_CONFIRMATION": "La nueva configuración cambia la autoridad de ejecución y requiere confirmación.",
    "errors.IDEMPOTENCY_CONFLICT": "La clave de idempotencia ya pertenece a otra solicitud.",
    "errors.INVALID_REQUEST": "Se rechazó la solicitud por no ser válida.",
    "errors.NO_ACTIVE_CONFIG": "No hay ninguna configuración activa publicada en el hub.",
    "errors.CONFIG_INVALID": "La configuración no superó la validación.",
    "errors.INPUT_INVALID": "Las entradas de la tarea no superaron la validación.",
    "errors.EXPECT_REQUIRED": "Indica la revisión esperada antes de publicar.",
    "errors.INTERNAL": "El hub informó de un error interno.",
    "errors.DAEMON_UNAVAILABLE": "No se puede conectar con el daemon.",
    "errors.CLIPBOARD_UNAVAILABLE": "No se pudo copiar el comando de checkout.",
    "errors.action_failed": "La acción falló (HTTP {status}).",
    "errors.backend_unreachable": "No se pudo conectar con el backend de escritorio.",
    "errors.review_failed": "No se pudo cargar la revisión.",
    "errors.failed_step": "No se pudo cargar el paso fallido."
  }
};

const languages = { en: "en-GB", es: "es-ES" };
const storageKey = "goworker.lang";
let language = "en";
const listeners = [];

function storedLanguage() {
  try {
    const value = localStorage.getItem(storageKey);
    return value in languages ? value : "en";
  } catch {
    return "en";
  }
}

function has(key) {
  return key in messages[language] || key in messages.en;
}

function t(key, params = {}) {
  const text = messages[language][key] ?? messages.en[key] ?? key;
  return text.replace(/\{(\w+)\}/g, (match, name) => (name in params ? String(params[name]) : match));
}

// tn picks the .one or .other entry for params.count using the language's plural rules.
function tn(key, params) {
  const form = new Intl.PluralRules(languages[language]).select(params.count) === "one" ? "one" : "other";
  return t(`${key}.${form}`, { ...params, count: new Intl.NumberFormat(languages[language]).format(params.count) });
}

function formatNumber(value) {
  return new Intl.NumberFormat(languages[language]).format(value);
}

function dateFormatter(options) {
  return new Intl.DateTimeFormat(languages[language], { timeZone: "UTC", hourCycle: "h23", ...options });
}

function formatDate(value) {
  return dateFormatter({ year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }).format(new Date(value));
}

function formatTime(value) {
  return dateFormatter({ hour: "2-digit", minute: "2-digit", second: "2-digit" }).format(new Date(value));
}

function applyStatic() {
  document.documentElement.lang = language;
  for (const node of document.querySelectorAll("[data-i18n]")) node.textContent = t(node.dataset.i18n);
  for (const [attribute, target] of [["i18nAriaLabel", "aria-label"], ["i18nPlaceholder", "placeholder"], ["i18nTitle", "title"]]) {
    const selector = `[data-i18n-${target}]`;
    for (const node of document.querySelectorAll(selector)) node.setAttribute(target, t(node.dataset[attribute]));
  }
  for (const button of document.querySelectorAll("[data-lang]")) {
    button.setAttribute("aria-pressed", String(button.dataset.lang === language));
  }
}

function setLanguage(next) {
  if (!(next in languages)) return;
  language = next;
  try {
    localStorage.setItem(storageKey, next);
  } catch {
    // Storage can be unavailable; the choice then lasts until the window closes.
  }
  applyStatic();
  for (const listener of listeners) listener();
}

function onLanguageChange(listener) {
  listeners.push(listener);
}

language = storedLanguage();
document.addEventListener("DOMContentLoaded", () => {
  applyStatic();
  for (const button of document.querySelectorAll("[data-lang]")) {
    button.addEventListener("click", () => setLanguage(button.dataset.lang));
  }
});
