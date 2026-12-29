enum AppIdentity {
    #if DEBUG || AGENTPROXY_DEVELOPMENT
    static let cliName = "agentproxy-dev"
    static let name = "AgentProxy Dev"
    static let platformLabel = "DEV · MACOS"
    static let environmentLabel = "Отдельная среда разработки"
    #else
    static let cliName = "agentproxy"
    static let name = "AgentProxy"
    static let platformLabel = "MACOS"
    static let environmentLabel = "Локальная маршрутизация агентов"
    #endif
}
