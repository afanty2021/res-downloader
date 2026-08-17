<template>
  <NModal :show="showModal" @update:show="(v: boolean) => emit('update:showModal', v)" preset="card"
          :title="t('magnet.filesModalTitle')" style="width: 640px">
    <NDataTable :columns="columns" :data="files" :row-key="(row: appType.TorrentFileInfo) => row.Index"
                :max-height="360"/>
    <template #footer>
      <NSpace justify="end">
        <NButton @click="emit('update:showModal', false)">{{ t("magnet.cancelBtn") }}</NButton>
        <NButton type="primary" @click="confirm">{{ t("magnet.confirm") }}</NButton>
      </NSpace>
    </template>
  </NModal>
</template>

<script lang="ts" setup>
import {computed, h, ref, watch} from "vue"
import {useI18n} from "vue-i18n"
import {NButton, NDataTable, NModal, NSpace, NCheckbox} from "naive-ui"
import type {DataTableColumns} from "naive-ui"
import appApi from "@/api/app"
import type {appType} from "@/types/app"
import {formatSize} from "@/func" // 已有工具（func.ts），勿重复实现

const props = defineProps<{ showModal: boolean; taskId: string }>()
const emit = defineEmits(["update:showModal", "confirmed"])
const {t} = useI18n()

const files = ref<appType.TorrentFileInfo[]>([])

const load = async () => {
  if (!props.taskId) return
  const res = await appApi.torrentFiles({id: props.taskId})
  if (res.code === 1 && Array.isArray(res.data.files)) {
    files.value = res.data.files
  } else if (res.code === 0) {
    window.$message?.error(res.message)
  }
}

watch(() => props.showModal, (v) => {
  if (v) load()
})

// 弹窗开着时另一任务的 metadata 到达会把本组件的 taskId 换成新任务：必须重载文件表，
// 否则确认会把 A 任务的勾选按下标写进 B 任务（串台）
watch(() => props.taskId, () => {
  if (props.showModal) load()
})

const toggle = (row: appType.TorrentFileInfo, checked: boolean) => {
  row.Selected = checked
}

const confirm = async () => {
  const res = await appApi.torrentSelect({id: props.taskId, indexes: selectedIndexes.value})
  if (res.code === 1) {
    emit("confirmed")
  } else {
    window.$message?.error(res.message)
  }
}

const selectedIndexes = computed(() => files.value.filter((f) => f.Selected).map((f) => f.Index))

const columns = computed<DataTableColumns<appType.TorrentFileInfo>>(() => [
  {
    title: "", key: "Selected", width: 40,
    render: (row) =>
        h(NCheckbox, {
          checked: row.Selected,
          "onUpdate:checked": (v: boolean) => toggle(row, v),
        }),
  },
  {title: t("magnet.colName"), key: "Path", ellipsis: {tooltip: true}},
  {title: t("magnet.colSize"), key: "Size", width: 100, render: (row) => formatSize(row.Size)},
])
</script>
