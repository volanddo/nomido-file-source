import { storeToRefs } from 'pinia'
import { computed, markRaw, unref } from 'vue'
import { useGettext } from 'vue3-gettext'
import {
  CreateShortcutModal,
  FileAction,
  useModals,
  useNomidocloudEntitlementStore,
  useResourcesStore,
  useSpacesStore
} from '@opencloud-eu/web-pkg'

export const useFileActionsCreateNewShortcut = () => {
  const { dispatchModal } = useModals()
  const { $gettext } = useGettext()

  const resourcesStore = useResourcesStore()
  const { currentFolder } = storeToRefs(resourcesStore)
  const spacesStore = useSpacesStore()
  const { currentSpace } = storeToRefs(spacesStore)
  const entitlementStore = useNomidocloudEntitlementStore()

  const actions = computed((): FileAction[] => [
    {
      name: 'create-shortcut',
      icon: 'external-link',
      handler: () => {
        if (entitlementStore.isWriteLocked) {
          return
        }
        dispatchModal({
          title: $gettext('Create a Shortcut'),
          confirmText: $gettext('Create'),
          customComponent: markRaw(CreateShortcutModal),
          customComponentAttrs: () => ({ space: unref(currentSpace) }),
          focusTrapInitial: '#create-shortcut-modal-url-input'
        })
      },
      label: () => {
        return $gettext('New Shortcut')
      },
      isVisible: () => {
        return unref(currentFolder)?.canCreate()
      },
      isDisabled: () => {
        return entitlementStore.isWriteLocked
      },
      class: 'oc-files-actions-create-new-shortcut'
    }
  ])

  return {
    actions
  }
}
