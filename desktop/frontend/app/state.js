"use strict";

const $ = (id) => document.getElementById(id);

const cancellableStatuses = new Set(["queued", "running", "awaiting_approval", "ready", "paused", "waiting"]);

const statusTones = {
  queued: "blue",
  running: "blue",
  cancelling: "amber",
  awaiting_approval: "amber",
  paused: "amber",
  paused_login_required: "amber",
  paused_config_changed: "amber",
  paused_decision_needed: "amber",
  paused_start_approval: "amber",
  paused_budget: "amber",
  waiting: "blue",
  ready: "blue",
  succeeded: "green",
  ready_to_deliver: "green",
  approved: "green",
  failed: "red",
  rejected: "red",
  expired: "red",
  interrupted: "red",
  pending: "amber",
  superseded: "neutral",
  changes_requested: "amber",
  delivery_started: "blue",
  delivered: "green",
  delivery_failed: "red",
};

const transcriptKinds = new Set([
  "agent_message", "agent_tool_call", "agent_tool_result", "agent_file_change", "agent_usage", "agent_error",
]);

const stateKinds = new Set([
  "queued", "running", "cancelling", "awaiting_approval", "ready", "paused", "waiting", "succeeded",
  "failed", "cancelled", "interrupted", "handled", "step_completed", "step_decided", "approval_approved", "approval_rejected",
  "approval_expired", "approval_cancelled", "approval_superseded", "approval_changes_requested",
  "config_published", "hub_paused", "hub_resumed", "budget_exhausted", "rail_blocked_admission",
  "autonomy_paused", "autonomy_resumed", "start_approval_on", "start_approval_off", "delivery_started", "delivered", "delivery_failed",
  "trigger_error", "trigger_paused", "trigger_resumed",
]);

let currentSnapshot = null;
// True once a person loaded older finished tasks; later snapshots then keep them.
let olderLoaded = false;
let currentUsage = null;
let currentTeam = null;
let currentConfigRevision = "";
let currentConfig = null;
let teamConfigLoaded = false;
let workflowsConfigLoaded = false;
let homeConfigChecked = false;
let teamDrawerState = null;
let workflowEditorState = null;
let workflowTemplateTrigger = null;
let pendingAuthorityPublish = null;
let pendingWorkflowAuthority = null;
let activeTab = "cockpit";
let usageByTask = {};
let filterProject = "";
let activeApproval = null;
let changesFormOpen = false;
let pendingRecoveryConfirm = null;
let pendingForceConfirm = false;
// The task open in the Work tab, or null while the tab shows the board.
let selectedTaskId = null;
let submittedTaskId = null;
let shownTaskId = null;
let shownApprovalKey = null;
let shownFailureKey = "";
let shownWorkKey = "";
let shownStepsKey = "";
let quotaCountdownTimer = null;
let catalogKey = "";
let recoveryKey = "";
let usageLoadedAt = 0;
let connectionError = null;
const taskEvents = new Map();
const maxTaskEvents = 1500;
const taskSteps = new Map();
// taskIntegration holds where each opened task's work stands on its way into a branch.
const taskIntegration = new Map();
const openTaskInputs = new Set();
// taskPaths holds the decisions and the question of each opened task.
const taskPaths = new Map();

// Pilot cockpit sources besides the snapshot: /providers and the /team roster.
let currentProviders = null;
let currentMembers = null;
let currentInbox = null;
let hubPausedAt = null;
// The automatic decisions the feed has shown, oldest first.
const autonomyEvents = [];
const maxAutonomyEvents = 100;
let cockpitLoadedAt = 0;
let cockpitWindowHours = 6;
let cockpitTimer = null;

// newTaskOpener gets the focus back when the new task form closes.
let newTaskOpener = null;
