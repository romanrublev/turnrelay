# turnrelay

[English](README.md) | [Русский](README.ru.md)

TurnRelay — транспорт на Go для передачи датаграмм через WebRTC TURN.
Его можно использовать как библиотеку, встроить в собственную сборку
sing-box или запустить как системный клиент. Нужны свой сервер и разрешение
на использование релея.

**Бета.** Текущая ветка рассчитана на sing-box **1.14.10**. Homebrew
устанавливает [опубликованный релиз](https://github.com/romanrublev/turnrelay/releases/latest),
который может отставать от исходников. См. [планы проекта](ROADMAP.ru.md).

| Задача | С чего начать |
|---|---|
| Установить клиент на Mac с Apple Silicon | [Homebrew и меню](packaging/homebrew/README.md) · [Профиль и проверка](app/README.md) |
| Собрать приложение для macOS или Linux | [Руководство по клиенту](app/README.md) |
| Встроить транспорт в приложение на Go | [Модуль sing-box](singbox/README.md) · [Пример в приложении](app/internal/engine/engine.go) |
| Настроить сервер и отдельный CLI | [Руководство по серверу](docs/server-setup.ru.md) и инструкция по мосту ниже |
| Участвовать в разработке | [Протокол](docs/protocol.md) · [Тесты](CONTRIBUTING.ru.md) · [Сравнение с VPNRouter](docs/vpnrouter-review.md) |

## Системный клиент

На macOS с Apple Silicon доступны готовые сборки клиента и меню.

```sh
brew tap romanrublev/turnrelay
brew install romanrublev/turnrelay/turnrelay
brew install romanrublev/turnrelay/turnrelay-tray  # по желанию
```

Для клиента нужны системная служба с правами root, локальный профиль и VPS.
Перед запуском прочитайте [инструкцию по установке и проверке](app/README.md).
Системный клиент пока использует VK. Библиотека, модуль sing-box и UDP-мост
также поддерживают собственный TURN-сервер со статическими учётными данными.

> **Риски для аккаунта.** Сервис звонков может ограничить такое использование
> и заблокировать аккаунт. Проверьте условия сервиса. В режиме exit проверяйте
> отпечаток сертификата сервера. См. [SECURITY.ru.md](SECURITY.ru.md).

## Как это работает

```
ваш трафик ─▶ sing-box (правила маршрутизации)
                 └─ wireguard endpoint ──detour──▶ turnrelay
                                                      │  N TURN-аллокаций,
                                                      │  каждая под видом медиа
                                                      ▼
                          TURN-релей (в вайтлисте) ──▶ ваш VPS ──▶ интернет
```

- **turnrelay** распределяет датаграммы между несколькими TURN-соединениями.
  Скорость, потери и порядок доставки зависят от сети.
- **WireGuard** проверяет подлинность пиров и шифрует внутренние IP-пакеты.
- **sing-box** применяет правила маршрутизации и выбирает выход.

Это сценарий с WireGuard. Можно также обойтись без моста `turnrelay-udp` и
зарегистрировать нативный outbound `turnrelay` прямо в sing-box (модуль
[`singbox/`](singbox/)), а от WireGuard отказаться совсем через режим
exit-сервера `turnrelay-server` (`"server_type": "exit"`), где сервер сам
подключается к адресам назначения. См. [singbox/README.md](singbox/README.md)
и [docs/server-setup.ru.md](docs/server-setup.ru.md#сервер-выход-без-wireguard).

Два сценария из одних и тех же кирпичей:

- **Выход за границей:** VPS вне ограниченной сети; turnrelay - точка выхода.
- **Detour:** VPS внутри ограниченной сети и пробрасывает трафик в другой
  туннель (VLESS, Hysteria2, ...), который уходит наружу, так что внешний
  туннель едет поверх turnrelay.

## Установка отдельного UDP-моста

Требуется Go 1.27+.

```bash
go install github.com/romanrublev/turnrelay/cmd/turnrelay-udp@latest
```

или из клона:

```bash
git clone https://github.com/romanrublev/turnrelay
cd turnrelay
make build        # соберёт bin/turnrelay-udp
```

## Запуск UDP-моста с WireGuard

Нужен VPS (точка выхода) и, для провайдера VK, ссылка на звонок VK.

**1. Настройте сервер.** На свежем Debian/Ubuntu VPS от root:

```bash
scp scripts/vps-setup.sh root@<vps-ip>:/root/
ssh root@<vps-ip> './vps-setup.sh <vps-ip>'
```

Скрипт установит WireGuard и серверную часть, выведет ключи WireGuard и
адрес, на который направлять клиента. Полное описание, включая клиентский
конфиг WireGuard: [docs/server-setup.ru.md](docs/server-setup.ru.md).

**2. Запустите клиентский мост.** На своей машине:

```bash
turnrelay-udp \
  -provider vk \
  -link https://vk.ru/call/join/<hash> \
  -server <vps-ip>:56004 \
  -n 18
```

Дождитесь `worker 0 up`. Мост слушает `127.0.0.1:9000` и представляет канал
как обычный UDP-сокет, на который WireGuard-клиент указывает свой `Endpoint`.

**3. Маршрутизируйте через sing-box.** Дайте sing-box endpoint `wireguard`,
чей пир - `127.0.0.1:9000`, и пусть его правила решают маршрутизацию.
Минимальный конфиг и ключи - в [docs/server-setup.ru.md](docs/server-setup.ru.md).

**Без WireGuard?** Запустите на VPS `turnrelay-server` вместо серверной части
релея: он сам терминирует транспорт и подключается к адресам назначения, с
аутентификацией по паролю. sing-box тогда устанавливает `"server_type":
"exit"` в outbound `turnrelay`, и endpoint `wireguard` не нужен; без sing-box
`turnrelay-proxy` - локальный SOCKS5-фронт для любого другого клиента. См.
[docs/server-setup.ru.md](docs/server-setup.ru.md#сервер-выход-без-wireguard).

## Настройка

Флаги `turnrelay-udp`:

| флаг | значение |
|---|---|
| `-provider` | `vk` (ссылка на звонок VK) или `static` (фиксированные учётные данные релея) |
| `-link` | ссылка на звонок VK; повторяйте для нескольких (провайдер `vk`) |
| `-turn`, `-turn-user`, `-turn-pass` | `host:port` релея и учётные данные (провайдер `static`) |
| `-server` | `host:port` вашего VPS с серверной частью |
| `-n` | число TURN-аллокаций (по умолчанию 30, около 18 на один credential) |
| `-mode` | обфускация: `srtp` (по умолчанию), `wrap`, `dtls` |
| `-tcp` | подключение к релею по TCP вместо UDP (медленнее, устойчивее) |
| `-listen` | локальный UDP-сокет (по умолчанию `127.0.0.1:9000`) |
| `-stats` | интервал логирования статистики |

Заметки:

- **UDP к релею - это дефолт и главный рычаг производительности.** TCP даёт
  деградацию «TCP поверх TCP»; переключайтесь на него только если UDP закрыт.
- **Соединения дают суммарную скорость, но они же - вектор бана.** Каждая
  аллокация выглядит как участник звонка. Держите `-n` умеренным; максимум 60.
- **Капча VK решается автоматически**, учётные данные кэшируются - обычно
  браузер не нужен.

## Документация

- [singbox/README.md](singbox/README.md) - нативный outbound `turnrelay` для
  sing-box и режим exit (на английском).
- [docs/protocol.md](docs/protocol.md) - протокол на проводе, шаг за шагом
  (на английском).
- [docs/server-setup.ru.md](docs/server-setup.ru.md) - настройка сервера и
  клиента.
- [ROADMAP.ru.md](ROADMAP.ru.md) - что готово и что запланировано.

## Благодарности

Построено на работе сообщества VK-TURN, с переиспользованием идей и, где
отмечено в заголовках файлов, кода из:

- [cacggghp/vk-turn-proxy](https://github.com/cacggghp/vk-turn-proxy) (GPL-3.0)
- [anton48/vk-turn-proxy-ios](https://github.com/anton48/vk-turn-proxy-ios) (GPL-3.0)
- [amurcanov/proxy-turn-vk-android](https://github.com/amurcanov/proxy-turn-vk-android) (GPL-3.0)

Подробности - в [NOTICE](NOTICE).

## Лицензия

GPL-3.0. См. [LICENSE](LICENSE).
