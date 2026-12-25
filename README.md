# ygg-picker

Sidecar для Linux: выбирает одного или несколько лучших публичных пиров
Yggdrasil по той же схеме, что `Tyr`/`yggmail-ng`, и держит их линки живыми.

Работает поверх **stock `yggdrasil-go`** через Admin API. Форкать ядро не нужно.

## Что делает

1. Скачивает каталог публичных пиров:
   `https://publicpeers.neilalexander.dev/publicnodes.json`
   (fallback: `https://peers.yggdrasil.link/publicnodes.json`).
2. Фильтрует: `up`, uptime ≥ 90%, только `tcp://`/`tls://`, не более 500
   кандидатов, только публичные IP.
3. **Stage A** — 5 TCP-подключений на кандидата, таймаут 3 с, 32 воркера.
   Считает медиану, jitter, p95 и потери; оставляет top-8.
4. **Stage B** — добавляет их как реальные линки через `addPeer`, ждёт
   поднятия и ancestry в `getTree`, считает:
   `score = latency_ms × (depth + 1)`.
5. Отбрасывает пиров из другого дерева (split network) и без ancestry.
6. Оставляет `top_n` лучших пиров (по умолчанию одного), если лучший из них
   лучше текущего более чем на 15%.
7. Запоминает backup — лучшего пира вне выбранного набора и в другой `/24`
   (IPv4) или `/48` (IPv6).
8. Раз в 10 секунд проверяет основной линк. Если он лежит 2 минуты —
   поднимает backup. Повторный failover не чаще раза в 10 минут.
9. Раз в 6 часов (настраивается) повторяет выбор.

## Важное отличие от Tyr

В `Tyr` пикер вызывает Rust-ядро напрямую через UniFFI. Здесь — JSON Admin API
обычного `yggdrasil-go`:

```json
{"request":"getPeers","arguments":{}}
{"request":"getTree","arguments":{}}
{"request":"addPeer","arguments":{"uri":"tls://host:443"}}
{"request":"removePeer","arguments":{"uri":"tls://host:443"}}
```

Ещё один нюанс: в mainline `getPeers.latency` — это **не свежий RTT линка**, а
EWMA времени ответа на подпись роутера, обновляемая примерно раз в 4 минуты.
Подробности: [yggdrasil-go#1403](https://github.com/yggdrasil-network/yggdrasil-go/issues/1403).
Поэтому stage B в mainline менее чувствителен к деградации, чем в Tyr. Stage A
меряет настоящий TCP RTT и остаётся точным.

## Требования

- Linux, `yggdrasil-go` 0.5.x (проверялась схема admin API из `develop`).
- В `yggdrasil.conf` должен быть включён Admin API:

```hjson
AdminListen: unix:///run/yggdrasil/yggdrasil.sock
```

или:

```hjson
AdminListen: tcp://127.0.0.1:9001
```

- Сборка `yggdrasil` должна поддерживать `tcp://` и `tls://`. Другие схемы
  этот пикер не проверяет (stage A делает TCP connect).
- Go 1.23+ для сборки.

## Сборка

```sh
go build -o ygg-picker ./cmd/ygg-picker
```

## Быстрый старт

```sh
# только stage A, без изменений в узле:
./ygg-picker -dry-run pick

# один полный выбор и применение:
./ygg-picker -admin unix:///run/yggdrasil/yggdrasil.sock pick

# демон:
./ygg-picker -config /etc/ygg-picker/config.json run
```

## Конфиг

Скопируйте `config.example.json` в `/etc/ygg-picker/config.json` и поправьте
пути. Все поля необязательны: пропущенные берут значения по умолчанию.

Ключевые поля:

| Поле | По умолчанию | Смысл |
|---|---|---|
| `admin` | `tcp://127.0.0.1:9001` | Admin API yggdrasil |
| `state_file` | `/var/lib/ygg-picker/state.json` | main/backup между запусками |
| `cache_file` | `/var/lib/ygg-picker/publicnodes.json` | кэш каталога |
| `cache_max_age` | `168h` | сколько можно использовать кэш без сети |
| `schemes` | `["tls","tcp"]` | только эти схемы |
| `a_top` | `8` | сколько кандидатов идёт в stage B |
| `a_probes` | `5` | TCP-проб на кандидата |
| `a_timeout` | `3s` | таймаут одной пробы |
| `a_workers` | `32` | параллельных проверок |
| `link_up_timeout` | `20s` | ждать поднятия линков |
| `settle` | `2s` | пауза после поднятия |
| `tree_wait` | `10s` | ждать ancestry |
| `hysteresis` | `0.15` | не переключаться на выигрыш < 15% |
| `top_n` | `1` | сколько лучших пиров держать; максимум `a_top` |
| `check_interval` | `10s` | период проверки main |
| `failover_down` | `2m` | сколько main должен лежать |
| `failover_min_gap` | `10m` | антифлаппинг |
| `repick_interval` | `6h` | периодический перевыбор; `0s` — выключить |
| `enforce_single` | `true` | legacy-режим для `top_n=1`: удалять все outbound-линки кроме main |

При `top_n > 1` picker оставляет N лучших пиров и удаляет остальные outbound-
линки. Выбранный набор сохраняется в `state.peers` и восстанавливается после
перезапуска Yggdrasil. `enforce_single` в этом режиме не нужен и игнорируется.

Пример для трёх лучших пиров:

```json
"top_n": 3,
"repick_interval": "0s",
"enforce_single": false
```

`repick_interval: 0s` отключает периодическую перестройку набора и полезен для
долгоживущих соединений (SSH, TCP-туннели).

## Команды

```sh
ygg-picker run       # демон (по умолчанию)
ygg-picker pick      # один выбор + применение
ygg-picker status    # состояние и текущие линки
ygg-picker -json ... # машиночитаемый вывод
```

## systemd

```sh
install -m 0755 ygg-picker /usr/local/bin/ygg-picker
install -d /etc/ygg-picker /var/lib/ygg-picker
install -m 0644 config.example.json /etc/ygg-picker/config.json
install -m 0644 contrib/ygg-picker.service /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now ygg-picker
```

Юнит по умолчанию запускается от root, потому что admin-сокет Yggdrasil обычно
имеет права `root:yggdrasil 0660`. Если у вас отдельный пользователь — добавьте
его в группу `yggdrasil` и раскомментируйте `User=`/`SupplementaryGroups=`.

## Ограничения

- Это не замена маршрутизации Yggdrasil. Пакеты идут через штатное ядро.
- `addPeer`/`removePeer` меняют только runtime. После перезапуска Yggdrasil
  вернётся к `Peers` из конфига; демон при старте снова применит свой выбор.
- `top_n > 1` удаляет из runtime все outbound-линки вне выбранного набора.
  Если нужны дополнительные статические пиры, оставьте `top_n=1` и поставьте
  `enforce_single=false`.
- Backup хранится в state и **не подключён** до failover. Набор `state.peers`
восстанавливается при следующем запуске picker.
- При потере admin-сокета демон не трогает узел, только пишет ошибку и
  повторяет на следующем тике.

## Проверка

```sh
go test ./...
go vet ./...
```

Тесты покрывают admin-протокол на фейковом Unix-сокете, фильтрацию каталога,
ранжирование по дереву, hysteresis, backup-диверсити и stage B с фейковым
ядром.


## Docker

В репозитории есть `Dockerfile` и `docker-compose.yml`. Рекомендуемая схема —
**два контейнера**: `yggdrasil` владеет TUN и сетевым namespace, а
`ygg-picker` подключается к этому же namespace через
`network_mode: "service:yggdrasil"`. Тогда picker видит admin на
`127.0.0.1:9001`, не требует `NET_ADMIN` и admin-порт не публикуется наружу.

### 1. Сгенерировать конфиг Yggdrasil

```sh
mkdir -p yggdrasil-config
docker run --rm --entrypoint /usr/bin/yggdrasil \
  ghcr.io/yggdrasil-network/yggdrasil-go:latest -genconf \
  > yggdrasil-config/config.conf
```

В `yggdrasil-config/config.conf` обязательно:

```hjson
AdminListen: tcp://127.0.0.1:9001
```

Если нужны входящие пиры:

```hjson
Listen: ["tcp://[::]:7743"]
```

`Peers` можно оставить пустым — picker сам добавит выбранного.

### 2. Конфиг picker

```sh
cp config.example.json picker-config.json
```

В `picker-config.json` поменяйте admin на TCP:

```json
"admin": "tcp://127.0.0.1:9001"
```

Пути `state_file` и `cache_file` уже указывают в `/var/lib/ygg-picker`,
который смонтирован как volume.

### 3. Запуск

```sh
docker compose pull ygg-picker
docker compose up -d
docker compose logs -f ygg-picker
```

Если нужна локальная сборка вместо GHCR-образа:

```sh
docker compose up -d --build
```

Проверка admin:

```sh
docker compose exec yggdrasil \
  yggdrasilctl -endpoint=tcp://127.0.0.1:9001 getPeers
```

### Важно про пересоздание контейнеров

`network_mode: "service:yggdrasil"` привязывает picker к network namespace
контейнера `yggdrasil`. Если пересоздать только `yggdrasil`, picker может
остаться в старом namespace. Пересоздавайте пару:

```sh
docker compose up -d --force-recreate yggdrasil ygg-picker
```

### Если нужен ygg0 на хосте

Схема выше держит TUN внутри контейнера. Чтобы интерфейс `ygg0` был виден
хосту и другим сервисам, используйте host networking для обоих сервисов:

```yaml
services:
  yggdrasil:
    network_mode: host
  ygg-picker:
    network_mode: host
```

В этом режиме `ports:` не нужны, а `AdminListen` всё равно должен слушать
только `127.0.0.1:9001`.

### Альтернатива: один контейнер

Если не хочется связки двух сервисов, можно положить оба бинарника в один
образ и запускать их через `s6-overlay`/`supervisord`. Это проще для
appliance-сценария, но нарушает правило «один процесс на контейнер» и требует
своего supervisor. Для большинства серверов sidecar-схема выше удобнее.


## Сборка релизов

GitHub Actions workflow `.github/workflows/release.yml` запускается по тегу
`v*` и собирает четыре статических бинарника:

- `ygg-picker-linux-amd64`
- `ygg-picker-linux-arm64`
- `ygg-picker-linux-armv7` (32-битный ARMv7)
- `ygg-picker-linux-armv6` (32-битный ARMv6, например Raspberry Pi 1/Zero 1)
- `SHA256SUMS`

Создать релиз:

```sh
git tag v1.0.0
git push origin v1.0.0
```

После этого workflow прогонит тесты, соберёт все четыре бинарника и прикрепит их к
GitHub Release вместе с контрольными суммами. Версия бинарника задаётся
через `-X main.version=$GITHUB_REF_NAME`.

Ручной запуск через `Actions → release → Run workflow` собирает артефакты,
но не создаёт Release, потому что запуск идёт не по тегу.


### Docker-образ в GHCR

Тот же workflow собирает multi-arch образ и пушит его в GitHub Container
Registry:

```text
ghcr.io/kei9taed/yggdrasil-peer-finder
```

Теги:

- `v1.0.1` — точный тег релиза;
- `1.0.1` — semver;
- `1.0` — major.minor;
- `latest` — на push тега `v*`;
- `sha-<commit>` — на каждый запуск.

Публикация выполняется с `GITHUB_TOKEN`, отдельные secrets не нужны. По
умолчанию пакет в GHCR приватный; если нужен публичный pull, открой
`Package settings → Change visibility → Public`.

Пример:

```sh
docker pull ghcr.io/kei9taed/yggdrasil-peer-finder:latest
```
