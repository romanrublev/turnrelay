<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/turnrelay.svg">
  <img src="docs/assets/turnrelay-light.svg" alt="TurnRelay Core — библиотека Go для передачи датаграмм через TURN" width="100%">
</picture>

[English](README.md) · [Xray-core](xray/README.md) · [sing-box](singbox/README.md) · [Go API](docs/api-v1.md) · [Переход с 0.x](docs/migration.md) · [Замеры](docs/benchmarks.md) · [Протокол](docs/protocol.md)

# TurnRelay Core

TurnRelay — **встраиваемая библиотека на Go для обмена UDP-пакетами
с одним заданным узлом через TURN**. Для каждой сессии приложение выбирает
совместимый узел TurnRelay. При смене сети оно вызывает `Dialer.Handover`
и продолжает использовать тот же `net.PacketConn`, пока TurnRelay
переподключается. При переключении пакеты могут потеряться или прийти
в другом порядке.

**Ядро v1.0.1** · Go 1.27 · GPL-3.0 · [Планы](ROADMAP.ru.md)

Внешние адаптеры [`xray/v0.1.1`](xray/README.md) (экспериментальный)
и [`singbox/v1.0.1`](singbox/README.md) регистрируются в коде приложения
на Go. В стандартных сборках Xray-core и sing-box подключить их через
JSON нельзя.

## Быстрый старт на локальной машине

Из корня репозитория запустите [пример с двумя узлами](examples/xray-paired/README.md).
Понадобится Go 1.27 и доступ к зависимостям. Пример сам запускает локальный
сервер Pion TURN и парный узел. Учётная запись на внешнем сервере не нужна.

```sh
make xray-paired
```

Можно также выполнить `(cd examples/xray-paired && go run .)`. Пример
запускает встроенный Xray-core v26.11.9, открывает два независимых потока
UDP и проверяет ответы в каждом до и после перезапуска TURN-сервера.
Приложение явно вызывает `Handover` для обоих потоков. В выводе должны
быть две разные сессии до перезапуска, те же сессии после переключения
и ноль активных воркеров после остановки. Автоматическое обнаружение
сбоя в этом примере не проверяется.

В [эксперименте с UDP FinalMask](experiments/xray-finalmask/README.md)
несколько клиентов подключаются к одному серверу mKCP. Стенд проверяет
автоматическое восстановление после перезапуска локального TURN-сервера.
Используется ревизия Xray `900fb489636b`. Для детектора гонок нужен компилятор C.

```sh
make xray-finalmask
```

**В этой ветке** можно выбрать UDP, TCP или TLS поверх TCP с проверкой
сертификата для подключения к TURN и [задать резервные серверы](docs/api-v1.md#turn-transport-and-failover-unreleased).
От TURN до парного узла пакеты по-прежнему идут по UDP. Команда
[`make xray-transports`](experiments/xray-finalmask/TRANSPORTS.md)
проверяет все три варианта с mKCP. Для новых параметров нужна локальная версия ядра.

[Стенд из двух контейнеров](experiments/xray-finalmask/NODES.md) сравнивает проверку всего пути и таймаут сокета при задержках и потерях пакетов.

См. [сравнение с прямым mKCP и стандартным TURN](experiments/xray-finalmask/RESULTS.md).
FinalMask и автоматическое восстановление пока доступны только в экспериментальном
модуле. В выпущенный адаптер Xray они не входят.

## Установка в приложение на Go

В своём модуле подключите ядро. Если встраиваете движок, выберите нужный адаптер.

```sh
go get github.com/romanrublev/turnrelay@v1.0.1

# Встроенный Xray-core
go get github.com/romanrublev/turnrelay/xray@v0.1.1

# Встроенный sing-box
go get github.com/romanrublev/turnrelay/singbox@v1.0.1
```

## Как это устроено

Для работы нужны разрешённый TURN-сервер и совместимый удалённый узел.
Первый пересылает пакеты. Второй понимает формат сессий TurnRelay.
Обычный UDP-сервис сам по себе для этой роли не подходит. Приложение
управляет маршрутами и выделяет каждому независимому потоку свою сессию
с отдельной очередью приёма.

```mermaid
flowchart LR
    A["Xray-core"] --> C["TurnRelay Core"]
    B["sing-box"] --> C
    C <--> D["TURN-сервер"]
    D <--> E["Парный узел"]
    E --> F["Приложение"]
```

[Описание релиза](docs/release-notes-v1.ru.md) · [История изменений](CHANGELOG.ru.md) · [Матрица проверок](docs/compatibility.md)

## Совместимость

| Движок | Что проверено локально на macOS arm64 | Подключение |
| --- | --- | --- |
| [Xray-core v26.11.9](xray/README.md) | Диспетчер Xray, UDP в обе стороны через локальный Pion TURN, изоляция и восстановление двух потоков по сигналу хоста | Экспериментальный outbound регистрируется из Go |
| [Xray 900fb489636b](xray/compat/900fb489636b.patch) | Те же тесты с учётом изменений API | `make xray-main` адаптирует временную копию модуля |
| [sing-box 1.14.10](singbox/README.md) | Регистрация и остановка, UDP до заданного узла, TCP и UDP через отдельный exit | Внешний Go-модуль |
| Mihomo 1.19.35 | Совместная сборка с `adapter/outbound` | Адаптера для передачи данных пока нет |

Для ядра v1.0.1 с исправлением обработки смены сети запущен отдельный
суточный тест. Итогов пока нет. Проверка с независимым интегратором
остаётся в планах. Использование этих версий в сторонних проектах
не подтверждено.

В отдельном [эксперименте FinalMask + mKCP](experiments/xray-finalmask/README.md)
поток сохранился после [перезапуска TURN через WAN](experiments/xray-finalmask/WAN.md).
Это один прогон через VPN с совместимым выходным узлом.

[Как устроена интеграция с Xray](docs/xray.md) · [Обсуждение Xray №7718](https://github.com/XTLS/Xray-core/discussions/7718)

## Проверки из корня репозитория

```sh
make xray                 # локальный TURN и встроенный Xray
make check                # ядро, оба адаптера, детектор гонок, манифесты
make check-xray-examples  # пример с двумя узлами и стенд FinalMask
make release-check        # импорт в чистых Go-проектах через локальный прокси
```

[Тест с двумя узлами](xray/turnrelay_test.go) показывает полный обмен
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

[Клиенты и CLI](https://github.com/romanrublev/turnrelay/tree/v0.7.0-beta)
и пакеты Homebrew остаются на v0.7.0-beta. Версия 1.x распространяется
в виде модулей Go. Перед обновлением прочитайте
[инструкцию по миграции](docs/migration.md).

[Разработка](CONTRIBUTING.ru.md) · [Безопасность](SECURITY.ru.md) · [VPNRouter](docs/vpnrouter-review.md) · [Лицензия](LICENSE) · [Авторы](NOTICE)
