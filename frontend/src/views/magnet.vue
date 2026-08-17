<template>
  <div class="p-4 h-full overflow-auto">
    <div class="flex gap-2 mb-4">
      <NInput v-model:value="magnetInput" clearable :placeholder="t('magnet.placeholder')"
              @keyup.enter="addTask"/>
      <NButton type="primary" :loading="adding" @click="addTask">{{ t("magnet.add") }}</NButton>
      <NButton @click="selectTorrentFile">{{ t("magnet.selectFile") }}</NButton>
    </div>

    <NDataTable :columns="columns" :data="tasks" :row-key="(row: appType.TorrentTaskView) => row.Id">
      <template #empty>{{ t("magnet.noData") }}</template>
    </NDataTable>

    <TorrentFilesModal v-model:showModal="filesModalShow" :task-id="filesModalTaskId"
                       @confirmed="onFilesConfirmed"/>
  </div>
</template>

<script lang="ts" setup>
import {computed, h, onActivated, onMounted, ref} from "vue"
import {useI18n} from "vue-i18n"
import {NButton, NDataTable, NInput, NPopconfirm, NProgress, NSpace, NTag, NCheckbox, NTooltip} from "naive-ui"
import type {DataTableColumns} from "naive-ui"
import appApi from "@/api/app"
import type {appType} from "@/types/app"
import {useEventStore} from "@/stores/event"
import {formatSize} from "@/func" // 已有工具（func.ts），勿重复实现
import TorrentFilesModal from "@/components/TorrentFilesModal.vue"

const {t} = useI18n()
const eventStore = useEventStore()

const magnetInput = ref("")
const adding = ref(false)
const tasks = ref<appType.TorrentTaskView[]>([])
const filesModalShow = ref(false)
const filesModalTaskId = ref("")
const removeDataChecked = ref(false)

// naive-ui 的 type prop 是字面量联合类型，返回宽化 string 过不了 vue-tsc——
// 对齐仓库先例（index.vue:367）用 any 返回
const statusTagType = (status: string): any => {
  switch (status) {
    case "metadata":
      return "info"
    case "downloading":
      return "success"
    case "paused":
      return "warning"
    case "done":
      return "success"
    case "error":
      return "error"
    default:
      return "default"
  }
}

const statusText = (status: string) => {
  switch (status) {
    case "metadata":
      return t("magnet.statusMetadata")
    case "downloading":
      return t("magnet.statusDownloading")
    case "paused":
      return t("magnet.statusPaused")
    case "done":
      return t("magnet.statusDone")
    case "error":
      return t("magnet.statusError")
    default:
      return status
  }
}

const formatSpeed = (n: number) => (n > 0 ? `${formatSize(n)}/s` : "-")

const upsertTask = (view: appType.TorrentTaskView) => {
  const idx = tasks.value.findIndex((x) => x.Id === view.Id)
  if (idx >= 0) {
    tasks.value[idx] = view
  } else {
    tasks.value.unshift(view)
  }
}

const onProgress = (data: appType.TorrentTaskView) => {
  upsertTask(data)
}

const onMetadata = (data: appType.TorrentMetadataEvent) => {
  filesModalTaskId.value = data.Id
  filesModalShow.value = true
}

const addTask = async () => {
  const uri = magnetInput.value.trim()
  if (!uri) return
  adding.value = true
  try {
    const res = await appApi.torrentAdd({uri})
    if (res.code === 1) {
      upsertTask({
        Id: res.data.id, Name: uri, Status: "metadata", Progress: 0,
        TotalSize: 0, CompletedSize: 0, Speed: 0, Peers: 0, SavePath: "", Message: "",
      })
      magnetInput.value = ""
      window.$message?.success(t("magnet.addSuccess"))
    } else {
      window.$message?.error(res.message)
    }
  } finally {
    adding.value = false
  }
}

const selectTorrentFile = async () => {
  const res = await appApi.openTorrentFileDialog()
  if (res.code !== 1 || !res.data.file) {
    if (res.code === 0) window.$message?.error(res.message)
    return
  }
  const addRes = await appApi.torrentAdd({filePath: res.data.file})
  if (addRes.code === 1) {
    window.$message?.success(t("magnet.addSuccess"))
  } else {
    window.$message?.error(addRes.message)
  }
}

const pauseTask = async (row: appType.TorrentTaskView) => {
  const res = await appApi.torrentPause({id: row.Id})
  if (res.code === 0) window.$message?.error(res.message)
}

const resumeTask = async (row: appType.TorrentTaskView) => {
  const res = await appApi.torrentResume({id: row.Id})
  if (res.code === 0) window.$message?.error(res.message)
}

const cancelTask = async (row: appType.TorrentTaskView, removeData: boolean) => {
  const res = await appApi.torrentCancel({id: row.Id, removeData})
  if (res.code === 1) {
    tasks.value = tasks.value.filter((x) => x.Id !== row.Id)
  } else {
    window.$message?.error(res.message)
  }
  removeDataChecked.value = false
}

const openFiles = async (row: appType.TorrentTaskView) => {
  filesModalTaskId.value = row.Id
  filesModalShow.value = true
}

const onFilesConfirmed = () => {
  filesModalShow.value = false
}

const openDir = (row: appType.TorrentTaskView) => {
  appApi.openFolder({filePath: row.SavePath}) // 键名 filePath，现有 handler 约定
}

const columns = computed<DataTableColumns<appType.TorrentTaskView>>(() => [
  {title: t("magnet.colName"), key: "Name", ellipsis: {tooltip: true}},
  {
    title: t("magnet.colSize"), key: "TotalSize", width: 100,
    render: (row) => formatSize(row.TotalSize),
  },
  {
    title: t("magnet.colProgress"), key: "Progress", width: 180,
    render: (row) =>
        h(NProgress, {
          type: "line", percentage: row.Progress,
          indicatorPlacement: "inside", processing: row.Status === "downloading",
        }),
  },
  {
    title: t("magnet.colSpeed"), key: "Speed", width: 110,
    render: (row) => formatSpeed(row.Speed),
  },
  {
    title: t("magnet.colPeers"), key: "Peers", width: 70,
    render: (row) => `${row.Peers}`,
  },
  {
    title: t("magnet.colStatus"), key: "Status", width: 120,
    render: (row) =>
        h(NTooltip, {trigger: "hover", placement: "top"}, {
          // Message 内联进 120px 的 NTag 会撑爆列，改为悬浮展示完整错误
          trigger: () => h(NTag, {size: "small", type: statusTagType(row.Status)}, {default: () => statusText(row.Status)}),
          default: () => row.Message || statusText(row.Status),
        }),
  },
  {
    title: t("magnet.colAction"), key: "action", width: 260,
    render: (row) =>
        h(NSpace, {size: "small"}, {
          default: () => {
            const btns: any[] = []
            if (row.Status === "downloading") {
              btns.push(h(NButton, {size: "tiny", onClick: () => pauseTask(row)}, {default: () => t("magnet.pause")}))
            }
            if (row.Status === "paused") {
              btns.push(h(NButton, {size: "tiny", onClick: () => resumeTask(row)}, {default: () => t("magnet.resume")}))
            }
            if (row.Status === "downloading" || row.Status === "paused") {
              btns.push(h(NButton, {size: "tiny", onClick: () => openFiles(row)}, {default: () => t("magnet.files")}))
            }
            if (row.SavePath) {
              btns.push(h(NButton, {size: "tiny", onClick: () => openDir(row)}, {default: () => t("magnet.openDir")}))
            }
            btns.push(h(NPopconfirm, {onPositiveClick: () => cancelTask(row, removeDataChecked.value)}, {
              trigger: () => h(NButton, {size: "tiny", type: "error", ghost: true}, {default: () => t("magnet.cancel")}),
              default: () => h("div", {}, [
                h("div", {class: "mb-1"}, t("magnet.cancelConfirm")),
                h(NCheckbox, {
                  size: "small",
                  checked: removeDataChecked.value,
                  "onUpdate:checked": (v: boolean) => (removeDataChecked.value = v),
                }, {default: () => t("magnet.removeData")}),
              ]),
            }))
            return btns
          },
        }),
  },
])

const fetchList = () => {
  appApi.torrentList().then((res) => {
    if (res.code === 1 && Array.isArray(res.data.list)) {
      tasks.value = res.data.list
    } else if (res.code === 0) {
      window.$message?.error(res.message)
    }
  })
}

onMounted(() => {
  fetchList()
  eventStore.addHandle({type: "torrentProgress", event: onProgress})
  eventStore.addHandle({type: "torrentMetadata", event: onMetadata})
})

// keepAlive 页面重新激活时全量重拉：热重建会替换 Uri-only 任务的 Id（旧行变幽灵），
// 且 rebuild 期间 list 短暂为空——切回本页即自愈
onActivated(fetchList)
</script>
