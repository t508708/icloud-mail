import { onBeforeUnmount, ref, watch } from "vue";

export function useFamilyDialogOperations(props) {
  const addMemberCodeLoading = ref(false);
  const addCodeReqLoading = ref(false);
  const joinCodeReqLoading = ref(false);
  const inviteLoading = ref(false);
  const inviteError = ref(null);
  const inviteTargetId = ref(null);
  const acceptLoading = ref(false);
  const acceptError = ref(null);
  const manualInvitationCode = ref("");

  function dialogOperation(sources, ...loadingFlags) {
    let generation = 0;
    watch([() => props.accountId, ...sources], () => {
      generation++;
      for (const flag of loadingFlags) flag.value = false;
    }, { flush: "sync" });
    onBeforeUnmount(() => { generation++; });
    return () => {
      const ticket = generation;
      return () => ticket === generation;
    };
  }

  const captureAdd = dialogOperation([
    () => props.ctx.addMemberVisible.value,
    () => props.ctx.addTargetId.value,
    () => props.ctx.addChallengeId.value,
    () => props.ctx.addMemberLoading.value,
  ], addMemberCodeLoading, addCodeReqLoading);
  const captureJoin = dialogOperation([
    () => props.ctx.joinOrganizerVisible.value,
    () => props.ctx.selectedOrganizerId.value,
    () => props.ctx.joinOrganizerChallengeId.value,
    () => props.ctx.joinOrganizerLoading.value,
  ], joinCodeReqLoading);
  const captureInvite = dialogOperation([() => props.ctx.inviteDialogVisible.value, inviteTargetId], inviteLoading);
  const captureAccept = dialogOperation([() => props.ctx.acceptDialogVisible.value], acceptLoading);

  watch(() => props.accountId, () => {
    inviteTargetId.value = null;
    manualInvitationCode.value = "";
    inviteError.value = acceptError.value = null;
  });

  return {
    addMemberCodeLoading, addCodeReqLoading, joinCodeReqLoading,
    inviteLoading, inviteError, inviteTargetId, acceptLoading, acceptError, manualInvitationCode,
    captureAdd, captureJoin, captureInvite, captureAccept,
  };
}
