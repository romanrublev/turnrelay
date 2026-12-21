<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/turnrelay.svg">
  <img src="docs/assets/turnrelay-light.svg" alt="TurnRelay Core — библиотека Go для передачи датаграмм через TURN" width="100%">
</picture>

[English](README.md) · [Xray-core](xray/README.md) · [sing-box](singbox/README.md) · [Go API](docs/api-v1.md) · [Переход с 0.x](docs/migration.md) · [Замеры](docs/benchmarks.md) · [Протокол](docs/protocol.md)

# TurnRelay Core

Библиотека Go для связи с одним заданным узлом по UDP. Приложение выбирает
адрес и управляет маршрутами. TurnRelay поддерживает соединения с TURN,
принимает и отправляет пакеты, восстанавливает связь при смене сети
и освобождает ресурсы при остановке.

**v1.0.1** · Go 1.27 · GPL-3.0 · [Планы](ROADMAP.ru.md)

Для работы нужны разрешённый TURN-сервер и совместимый удалённый узел.
Первый пересылает пакеты. Второй понимает формат сессий TurnRelay.
Обычный UDP-сервис сам по себе для этой роли не подходит.

```mermaid
flowchart LR
    A["Xray-core"] --> C["TurnRelay Core"]
    B["sing-box"] --> C
    C <--> D["TURN-сервер"]
    D <--> E["Парный узел"]
    E --> F["Приложение"]
```

[Описание релиза](docs/release-notes-v1.ru.md) · [История изменений](CHANGELOG.ru.md) · [Матрица проверок](docs/compatibility.md)

## Установка

В каталоге своего Go-модуля подключите ядро.

```sh
go get github.com/romanrublev/turnrelay@v1.0.1
```

Для **sing-box** добавьте отдельный адаптер с тегом `singbox/v1.0.1`.

```sh
go get github.com/romanrublev/turnrelay/singbox@v1.0.1
```

Для **встроенного Xray** добавьте экспериментальный адаптер с тегом `xray/v0.1.1`.

```sh
go get github.com/romanrublev/turnrelay/xray@v0.1.1
```

Зарегистрируйте адаптер из Go до запуска движка. Оба адаптера внешние.
В стандартных сборках одной настройки JSON недостаточно.

## Совместимость

| Движок | Что проверено локально на macOS arm64 | Подключение |
| --- | --- | --- |
| [Xray-core v26.11.9](xray/README.md) | Диспетчер Xray, UDP в обе стороны через локальный Pion TURN, изоляция и восстановление двух потоков по сигналу хоста | Экспериментальный outbound регистрируется из Go |
| [Xray 900fb489636b](xray/compat/900fb489636b.patch) | Те же тесты с учётом изменений API | `make xray-main` адаптирует временную копию модуля |
| [sing-box 1.14.10](singbox/README.md) | Регистрация и остановка, UDP до заданного узла, TCP и UDP через отдельный exit | Внешний Go-модуль |
| Mihomo 1.19.35 | Совместная сборка с `adapter/outbound` | Адаптера для передачи данных пока нет |

Суточный тест v1.0.0 ещё идёт. Для проверки исправления в v1.0.1 нужен
отдельный запуск. Проверка с независимым интегратором остаётся в планах.
Использование этих версий в сторонних проектах не подтверждено.

[Как устроена интеграция с Xray](docs/xray.md) · [Проект обсуждения с XTLS](docs/xray-discussion.md)

## Проверки из корня репозитория

```sh
make xray             # локальный TURN и встроенный Xray
make check            # тесты, детектор гонок, манифесты всех модулей
make release-check    # импорт в чистых Go-проектах через локальный прокси
```

[Пример с двумя узлами](xray/turnrelay_test.go) показывает полный обмен
через Xray. [Docker-тест](test/integration/README.md) проверяет совместимость
с coturn, независимым сервером и WireGuard.

## Открытие сессии

Импортируйте `github.com/romanrublev/turnrelay`, `fmt` и `net`. Ограничьте
срок действия `ctx` с учётом подключения и ожидания ответа. В `cfg.Server`
передайте IP и порт парного узла mux, который возвращает полученные пакеты.
Задайте адрес и реквизиты TURN, пароль сессии и проверенный отпечаток
сертификата парного узла.

```go
pc, err := turnrelay.OpenPacket(ctx, cfg)
if err != nil {
	return err
}
defer pc.Close()
_, err = pc.WriteTo([]byte("ping"), net.UDPAddrFromAddrPort(cfg.Server))
if err != nil {
	return err
}
buf := make([]byte, turnrelay.MaxPayload)
n, _, err := pc.ReadFrom(buf)
if err != nil {
	return err
}
if string(buf[:n]) != "ping" {
	return fmt.Errorf("unexpected echo")
}
return nil
```

На каждый независимый поток нужна своя сессия. По умолчанию в сессии
работает один воркер TURN. Размер пакета до обёртывания — от 1 до 1400 байт.
Учитывайте MTU пути и [служебные префиксы](docs/migration.md). Возможны потери и
переупорядочивание UDP. Успешная запись означает постановку в очередь.
Для управления вручную есть `New`, `Start`, `WaitReady`, `Stats` и `Handover`.

## Переход с 0.x

[Клиенты и утилиты](https://github.com/romanrublev/turnrelay/tree/v0.7.0-beta)
и пакеты Homebrew остаются на v0.7.0-beta. Перед обновлением прочитайте
[инструкцию по миграции](docs/migration.md).

[Разработка](CONTRIBUTING.ru.md) · [Безопасность](SECURITY.ru.md) · [VPNRouter](docs/vpnrouter-review.md) · [Лицензия](LICENSE) · [Авторы](NOTICE)
