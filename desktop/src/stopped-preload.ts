import { contextBridge, ipcRenderer } from 'electron'

contextBridge.exposeInMainWorld('conductorStopped', {
  restart: (): Promise<void> => ipcRenderer.invoke('conductor:stoppedRestart'),
  showLog: (): Promise<void> => ipcRenderer.invoke('conductor:stoppedLog'),
})
