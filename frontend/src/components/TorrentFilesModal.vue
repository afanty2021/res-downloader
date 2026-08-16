<template>
  <NModal :show="showModal" @update:show="(v: boolean) => emit('update:showModal', v)" preset="card"/>
</template>
<script lang="ts" setup>
defineProps<{showModal: boolean; taskId: string}>()
const emit = defineEmits(["update:showModal", "confirmed"])
</script>
