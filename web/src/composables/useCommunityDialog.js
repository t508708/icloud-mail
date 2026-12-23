import { reactive } from "vue";

const state = reactive({
  open: false,
  source: "general",
  diagnosticText: "",
});

export function useCommunityDialog() {
  function openCommunityDialog({ source = "general", diagnosticText = "" } = {}) {
    state.source = source || "general";
    state.diagnosticText = typeof diagnosticText === "string" ? diagnosticText : "";
    state.open = true;
  }

  function closeCommunityDialog() {
    state.open = false;
  }

  return {
    state,
    openCommunityDialog,
    closeCommunityDialog,
  };
}
