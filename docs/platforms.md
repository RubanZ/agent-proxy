# Платформенная матрица

Цель продукта — macOS, Windows, Linux. SwiftUI остаётся GUI Mac; Windows/Linux используют self-contained .NET/Avalonia Fluent 2 без WebView. Наличие Go-ядра или cross-build не считается проверенной desktop-поддержкой.

| Проверка | macOS | Windows | Linux |
| --- | --- | --- | --- |
| Нативный GUI | SwiftUI + MenuBarExtra | Fluent 2, Win32 окно | Fluent 2, X11 окно |
| Профили, независимые маршруты, состояние | Общий Go core | Общий Go core | Общий Go core |
| URL с реквизитами | Общий parser через stdin, отдельные поля/SecureField | Общий parser, masked PasswordChar | То же |
| Хранилище | Keychain + Unix permissions | DPAPI CurrentUser + DACL, user SID pipe | Secret Service + Unix permissions |
| Guard | Проверяемый Seatbelt для дерева | Запуск заблокирован | Запуск заблокирован |
| Strict | Запуск заблокирован | Запуск заблокирован | Запуск заблокирован |
| Ограниченный API-режим | Явный выбор | Явный выбор | Явный выбор |
| Пакет | ZIP с universal `.app` (arm64 + x86_64) | ZIP с exe/CLI/runtime | tar.gz с executable/CLI/runtime |
| Подпись | ad-hoc, без notarization | unsigned | unsigned |

Результаты конкретного CI должны оцениваться по job каждой ОС: actual UI smoke требует видимого нативного окна, редактирования профиля и обращения к настоящему core. Linux запускается в Xvfb+D-Bus с временным Secret Service, Windows — на GitHub-hosted desktop runner. Это автоматический smoke, не ручная проверка физического дисплея, экранного диктора, всех оконных менеджеров или настоящих аккаунтов агентов. macOS проверяется также на локальном Mac в отдельном staged bundle.

Теги версии и workflow_dispatch создают только Actions artifacts; релиз/тег вручную в рамках этой работы не создаётся. Артефакты не имеют production-подписи. Перед будущим production нужны Developer ID/notarization, Authenticode и доверенная доставка Linux, реальная изоляция Windows/Linux и отдельная авторизованная acceptance без восстановления недостающих данных usage.

CI package manifest проверяет SHA256 каждого файла, рядом с архивом есть его SHA256. При скачивании сверяйте checksum до запуска. В пакетах не допускаются auth.json, state.json, credentials, локальные профили, сессии и DPAPI blobs.

## Что проверено 25 декабря 2026

В таблице приведены результаты первой проверки на трёх платформах. Тесты работали без доступа к аккаунтам провайдеров. [Текущие проверки в GitHub Actions](https://github.com/RubanZ/agent-proxy/actions/workflows/desktop.yml) показывают результаты для каждой новой сборки.

| Среда выполнения | Наблюдавшийся запуск | Проверенные функции | Что этим не доказано |
| --- | --- | --- | --- |
| hosted macos-15-intel и локальный ARM Mac | SwiftUI window + собственное ядро; universal arm64/x86_64 с проверкой обеих slices и ad-hoc подписи | Настоящий editor, Keychain save/reopen, три одновременных CLI-маршрута, отказ upstream, запрет прямых соединений ребёнка, Swift XCTest и Go race/vet | Runtime на macOS 14, notarization, системная DNS/XPC изоляция, production acceptance |
| hosted Windows Server 2025 (`windows-2025-vs2026`), runtime build 26100 | Win32 окно Fluent 2 + собственное ядро и CLI | Настоящий editor, Unicode/single percent-decode, DPAPI save/reopen, IPC roundtrip, конкурентное создание приватной DACL, три API-маршрута, отказ без fallback, usage dedupe, запрет Guard/Strict | Физический desktop Windows 10/11, Authenticode, WFP/AppContainer, запускаемый из GUI настоящий авторизованный агент |
| hosted Ubuntu 24.04.5 LTS, Xvfb/D-Bus | X11 окно Fluent 2 + собственное ядро и CLI | Настоящий editor, Secret Service save/reopen, три API-маршрута, отказ без fallback, usage dedupe, запрет Guard/Strict | Wayland без XWayland, другие дистрибутивы/ARM, namespace/cgroup isolation, production signing |

CLI integration запускает `curl` в роли тестового агента и отдельные синтетические прокси на loopback. Она проверяет настоящий `run` и независимость маршрутов Codex/Claude/agy, но не подтверждает совместимость каждой версии стороннего агента. Перед принятием production нужны проверки на пользовательских Windows/Linux desktop и ручной аудит клавиатуры/экранного диктора. Снимки в Actions относятся только к собственным тестовым окнам. Наблюдаемые usage-события в smoke — синтетические; UI обычного нового профиля остаётся в состоянии «неизвестно».
