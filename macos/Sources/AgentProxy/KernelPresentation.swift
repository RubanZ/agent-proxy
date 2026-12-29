import Foundation

struct KernelPresentation {
    let status: String
    let primary: String?
    let notice: String?
    let showIntegrity: Bool
    init(_ state: ConnectionEngineStatus?) {
        let installed = state?.installedVersion.flatMap { $0.isEmpty ? nil : $0 } ?? (state?.state == "ready" ? state?.version : nil)
        let available = state?.availableVersion ?? ""
        showIntegrity = installed != nil && state?.state == "ready"
        if state?.state == "invalid" { status = "Ядро не прошло проверку целостности" }
        else if let installed {
            if state?.updateState == "checked", !available.isEmpty, state?.canInstall != true {
                status = installed == available ? "\(installed) — установлена последняя совместимая версия" : "Установлена версия \(installed). Более новой совместимой версии нет"
            } else { status = "Установлена версия \(installed)" }
        } else { status = "Ядро не установлено" }
        primary = state?.canInstall == true && !available.isEmpty && state?.updating != true ? (installed == nil ? "Установить \(available)" : "Обновить до \(available)") : nil
        if state?.updateState == "error" { notice = state?.updateMessage?.isEmpty == false ? state?.updateMessage : "Не удалось проверить выпуски. Повторите попытку" }
        else if state?.updating == true { notice = state?.updateMessage }
        else { notice = nil }
    }
}
