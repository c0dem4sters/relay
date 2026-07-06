# Relay — надёжная доставка вебхуков (Design / ТЗ)

> Рабочее имя проекта: **`relay`**. Язык: **Go 1.25+**. Статус: дизайн, до кода.
> Документ на русском — чтобы владелец полностью понимал систему. Публичные README/ADR при сдаче делаем на английском (портфолио для US-аудитории).

---

## 1. Что это и зачем (простыми словами)

Одна программа хочет сообщить другой «случилось событие» (заказ оплачен, файл загружен). Она делает HTTP-запрос на чужой URL — это **вебхук**. Проблема: чужой сервер может лежать, отвечать медленно, а слать напрямую — значит рисковать потерять событие, доставить дважды или повиснуть в ожидании.

**`relay` — это «почта» для таких сообщений.** Клиент отдаёт событие нам через API, а мы гарантируем доставку: с ретраями, ровно один раз (насколько это возможно), с подписью и без блокировки клиента.

Это реальная коммерческая категория (Svix, Hookdeck, часть Stripe/GitHub). Проект — флагман портфолио: показать честную backend-инженерию, где каждый компонент стека **заслужен задачей**, а не приклеен ради моды.

### Цель проекта (портфолио)
- Показать senior-уровень системного дизайна и Go: осознанные границы, правильные паттерны, реальные тесты.
- Дать «range» рядом с Python-репозиториями: инфраструктурный Go.
- Всё запускается одной командой и реально работает — не игрушка.

---

## 2. Функциональные требования (что система умеет)

1. **Мультитенантность.** Клиент = «tenant». У tenant'а есть API-ключи для доступа к нашему API.
2. **Управление endpoint'ами.** Tenant регистрирует адреса-получатели (URL), у каждого свой секрет для подписи, фильтр по типам событий, вкл/выкл.
3. **Отправка события.** `POST /v1/events` с типом события и JSON-payload → мы принимаем (202), кладём в очередь и **сразу отвечаем**, не дожидаясь доставки.
4. **Fan-out.** Одно событие рассылается на все активные endpoint'ы tenant'а, подписанные на этот тип. Каждая пара (событие × endpoint) = одна **delivery**.
5. **Надёжная доставка.** Воркеры делают HTTP POST на URL endpoint'а. Успех = ответ 2xx.
6. **Ретраи с backoff.** Не 2xx / таймаут / сеть → повтор с экспоненциальной задержкой + jitter, до N попыток.
7. **Dead-letter.** Исчерпали попытки → delivery помечается `exhausted` и попадает в «недоставленное» (видно через API, можно ручной retry).
8. **Идемпотентность.** Клиент шлёт `Idempotency-Key`; повторная отправка того же ключа не создаёт дубликат события.
9. **Подпись (безопасность).** Каждый исходящий вебхук подписан **HMAC-SHA256** секретом endpoint'а + timestamp; получатель может проверить подлинность и отбить **replay** (старые/повторные запросы).
10. **Rate limiting.** Ограничение частоты на tenant'а (и на endpoint) — защита нас и получателей.
11. **Наблюдаемость статуса.** Через API видно: событие, его delivery, все попытки, коды ответов, когда следующий ретрай.

### Non-goals (сознательно НЕ делаем — YAGNI)
- ❌ Веб-дашборд/UI (только REST API; максимум простая status-страница позже).
- ❌ Биллинг, тарифы, платежи.
- ❌ OAuth/пользователи/роли — только API-ключи на tenant.
- ❌ Мульти-регион, гео-репликация.
- ❌ Реестр схем событий, трансформации payload.
- ❌ «Настоящий» exactly-once — его не существует в распределённых системах. Мы честно делаем **at-least-once + идемпотентность**, и пишем это прямо (это senior-сигнал, а не слабость).

---

## 3. Архитектура (высокий уровень)

Один репозиторий (Go monorepo, один `go.mod`), **три бинаря** из общего ядра:

```
                 ┌────────────────────────────────────────────────────┐
   POST /v1/events                                                     │
  (клиент)  ──────▶  [ api ]  ── пишет в БД (событие + deliveries      │
                        │        + запись в outbox) ОДНОЙ транзакцией   │
                        ▼                                               │
                   ┌─────────┐        polling publisher                 │
                   │Postgres │◀──── [ dispatcher ] ── берёт "созревшие" │
                   │ (истина)│       deliveries (FOR UPDATE SKIP LOCKED)│
                   └─────────┘            │ публикует в очередь          │
                        ▲                 ▼                             │
                        │            ┌──────────┐                       │
      обновляет статус  │            │ RabbitMQ │  (раздача работы,      │
      попытки/ретрая    │            └──────────┘   backpressure, DLQ)  │
                        │                 │                             │
                        │                 ▼                             │
                        └────────── [ worker ] ── HTTP POST на endpoint │
                                        │          + HMAC-подпись        │
                                        ▼                               │
                                  чужой сервер (получатель вебхука)     │
   Redis: идемпотентность-ключи, rate-limit, dedup ────────────────────┘
```

**Три процесса:**
- **`api`** — принимает HTTP от клиентов: валидация, запись события и deliveries, отдача статусов. Лёгкий, синхронный, масштабируется по входящему трафику.
- **`dispatcher`** — «polling publisher» паттерна Outbox: опрашивает БД на «созревшие» deliveries (`next_attempt_at <= now`), публикует их в RabbitMQ. Мост БД→брокер.
- **`worker`** — берёт из RabbitMQ, делает подписанный HTTP-запрос, по результату обновляет delivery (успех / ретрай с backoff / dead-letter). Тяжёлый, фоновый, масштабируется по объёму доставок.

### Почему именно так (это спросят на собесе — и это senior-сигнал)

**Почему Postgres — источник истины, а RabbitMQ — только транспорт?**
БД хранит долговременное состояние, расписание ретраев (`next_attempt_at`) и аудит всех попыток — это надёжно и запрашиваемо. Брокер плохо умеет «повтори через 5 минут» и «покажи историю». Поэтому **когда доставлять** решает БД, а **раздать работу воркерам прямо сейчас** — брокер.

**Зачем тогда брокер вообще, если есть `SELECT ... FOR UPDATE SKIP LOCKED`?**
Честно: воркеры могли бы и напрямую забирать из БД (SKIP LOCKED так и умеет). Брокер добавляет: (1) развязку быстрого polling-цикла от медленных HTTP-воркеров, (2) **backpressure** через `prefetch`/`ack` — воркер берёт ровно столько, сколько тянет, (3) простое горизонтальное масштабирование потребителей одной очереди, (4) естественный **DLQ** для «ядовитых» сообщений. В ТЗ это описано явно — чтобы было видно, что выбор осознанный, а не «прикрутил модное».

**Зачем Outbox, если можно из хендлера сразу пульнуть в RabbitMQ?**
Между «закоммитил в БД» и «опубликовал в брокер» есть окно: упадём между ними — событие потеряно или задвоено. Outbox пишет намерение опубликовать **в той же транзакции**, что и данные; отдельный publisher уже надёжно доставит его в брокер. Ноль потерянных событий.

---

## 4. Ключевые паттерны (то, что ты просил — «паттерны и тд»)

| # | Паттерн | Зачем здесь |
|---|---|---|
| 1 | **Hexagonal / Ports & Adapters** | Ядро (`domain`) определяет интерфейсы (порты); Postgres/RabbitMQ/Redis — адаптеры. Ядро тестируется без инфраструктуры, зависимости меняются без переписывания логики. |
| 2 | **Repository** | `EndpointRepository`, `MessageRepository`, `DeliveryRepository` — интерфейсы поверх БД. Бизнес-логика не знает про SQL. |
| 3 | **Transactional Outbox (polling publisher)** | Атомарная запись данных + гарантированная публикация в брокер. Нет потерянных событий. |
| 4 | **Competing Consumers / Worker Pool** | Много воркеров разбирают одну очередь; `FOR UPDATE SKIP LOCKED` в dispatcher'е исключает двойную выборку; пул горутин делает HTTP параллельно. |
| 5 | **Exponential Backoff + Jitter** | Ретраи с растущей задержкой и случайным разбросом — без «шторма ретраев». Ограничены max-попытками. |
| 6 | **Dead Letter Queue** | Исчерпанные доставки уходят в «недоставленное», а не крутятся вечно. |
| 7 | **Idempotency Key** | Клиентский ключ + `UNIQUE`-констрейнт в БД + быстрый чек в Redis → повтор не создаёт дубль. |
| 8 | **HMAC-подпись + Replay-protection** | Подпись тела + timestamp; получатель проверяет подлинность и отбивает повтор старого запроса. Твой ИБ-差别изатор, встроенный в суть. |
| 9 | **Rate Limiting (token bucket в Redis)** | Частота на tenant/endpoint. Защита от абьюза и от заваливания получателей. |
| 10 | **Graceful Shutdown** | По SIGTERM/SIGINT: `context` отменяется, воркеры дорабатывают взятое, соединения закрываются. |
| 11 | **Circuit Breaker (per-endpoint)** — *stretch* | Если endpoint стабильно мёртв — временно перестаём его долбить. Опционально, инкремент 4. |
| 12 | **Dependency Injection руками (constructor injection)** | Никаких DI-фреймворков; всё связывается явно в `main`. Идиоматично для Go. |

---

## 5. Модель данных (Postgres)

```
tenants
  id            uuid pk
  name          text
  created_at    timestamptz

api_keys
  id            uuid pk
  tenant_id     uuid fk -> tenants
  key_hash      text            -- храним ХЕШ ключа, не сам ключ
  created_at    timestamptz

endpoints
  id            uuid pk
  tenant_id     uuid fk
  url           text
  secret        text            -- секрет для HMAC-подписи исходящих
  event_types   text[]          -- на какие типы событий подписан
  is_active     bool
  created_at    timestamptz

messages                         -- принятое событие (одно на отправку)
  id             uuid pk
  tenant_id      uuid fk
  event_type     text
  payload        jsonb
  idempotency_key text
  created_at     timestamptz
  UNIQUE (tenant_id, idempotency_key)   -- защита от дублей на уровне БД

deliveries                       -- одна доставка = событие × endpoint
  id              uuid pk
  message_id      uuid fk -> messages
  endpoint_id     uuid fk -> endpoints
  status          text        -- pending | in_flight | success | exhausted
  attempt_count   int
  next_attempt_at timestamptz  -- когда dispatcher имеет право взять
  last_status_code int
  last_error      text
  created_at      timestamptz
  updated_at      timestamptz
  INDEX (status, next_attempt_at)   -- горячий индекс для выборки "созревших"

delivery_attempts                -- аудит каждой попытки (история)
  id            uuid pk
  delivery_id   uuid fk
  attempt_no    int
  status_code   int
  error         text
  duration_ms   int
  attempted_at  timestamptz
```

`outbox` в MVP реализуем через сами `deliveries` (таблица = durable-очередь: строки со `status=pending, next_attempt_at<=now`). Отдельная `outbox`-таблица — возможное усложнение, вводим только если понадобится разнести «данные» и «намерение опубликовать»; на старте не нужна (YAGNI).

---

## 6. API (REST v1)

Аутентификация: заголовок `Authorization: Bearer <api_key>`. Формат — JSON.

| Метод | Путь | Назначение |
|---|---|---|
| `POST` | `/v1/endpoints` | создать endpoint |
| `GET` | `/v1/endpoints` | список endpoint'ов tenant'а |
| `GET` | `/v1/endpoints/{id}` | один endpoint |
| `PATCH` | `/v1/endpoints/{id}` | изменить (url, типы, вкл/выкл) |
| `DELETE`| `/v1/endpoints/{id}` | удалить |
| `POST` | `/v1/events` | **отправить событие** (заголовок `Idempotency-Key`) → `202 Accepted`, вернёт `event_id` и созданные deliveries |
| `GET` | `/v1/events/{id}` | событие + статусы его deliveries |
| `GET` | `/v1/deliveries/{id}` | доставка + список попыток |
| `POST` | `/v1/deliveries/{id}/retry` | ручной повтор dead-letter доставки |
| `GET` | `/healthz` | liveness (жив ли процесс) |
| `GET` | `/readyz` | readiness (готов ли: БД/брокер/redis доступны) |
| `GET` | `/metrics` | Prometheus-метрики |

**Подпись исходящего вебхука** (то, что видит получатель):
```
POST <endpoint.url>
X-Relay-Id:        <delivery_id>
X-Relay-Timestamp: <unix_seconds>
X-Relay-Signature: v1=<hex(HMAC_SHA256(secret, "<timestamp>.<body>"))>
Content-Type:      application/json

<payload>
```
Получатель проверяет: свежий timestamp (окно, напр. ±5 мин → replay-защита) и совпадение подписи.

---

## 7. Технологический стек

| Слой | Выбор | Обоснование |
|---|---|---|
| Язык | **Go 1.25+** | конкурентность под задачу, статическая типизация, крошечные образы (floor задан goose/v3 — см. `docs/adr/0001-go-toolchain-version.md`) |
| HTTP | stdlib `net/http` + **`chi`** роутер | без тяжёлого фреймворка; явные middleware |
| БД-драйвер | **`pgx` v5** | лучший Postgres-драйвер для Go |
| SQL-доступ | **`sqlc`** | генерирует типобезопасный Go из `.sql`; учит SQL, ноль ORM-магии |
| Миграции | **`goose`** | простые up/down SQL-миграции |
| Брокер | **RabbitMQ** (`amqp091-go`) | правильный брокер для per-message ретраев/DLQ (Kafka тут была бы ошибкой) |
| Кэш/лимиты | **Redis** (`go-redis`) | idempotency-ключи, token-bucket rate-limit, dedup |
| Конфиг | env через `env`/`viper` (лёгкий) | 12-factor |
| Логи | `log/slog` (stdlib) — структурные JSON | наблюдаемость |
| Метрики | `prometheus/client_golang` | `/metrics` |
| Тесты | `testing` + **`testcontainers-go`** | реальные Postgres/Redis/RabbitMQ в тестах, не моки |
| Контейнер | multi-stage → **distroless/static** | образ ~10–15 МБ вместо ~200 |
| Оркестрация | **Kubernetes** (Kustomize base+overlays), локально **`kind`** | демонстрирует orchestration честно |
| CI/CD | **GitHub Actions** | ruff-аналог для Go: `golangci-lint` + `go vet` + тесты+coverage + сборка образов в GHCR |

---

## 8. Структура репозитория (идиоматичный Go)

```
relay/
  cmd/
    api/main.go              # бинарь приёма
    dispatcher/main.go       # бинарь polling-publisher
    worker/main.go           # бинарь доставки
  internal/
    domain/                  # ядро: типы (Message, Endpoint, Delivery) + порты (интерфейсы). Без внешних зависимостей.
    ingest/                  # логика приёма события (fan-out, идемпотентность)
    dispatch/                # логика выборки созревших deliveries и публикации
    delivery/                # HTTP-отправка, HMAC-подпись, политика backoff, решение о ретрае
    store/postgres/          # адаптеры репозиториев (pgx + sqlc)
    queue/rabbitmq/          # адаптер брокера (publisher + consumer)
    cache/redis/             # адаптеры идемпотентности и rate-limit
    httpapi/                 # chi-хендлеры, middleware (auth, rate-limit, logging), DTO
    config/                  # чтение env
    observability/           # slog + prometheus
  db/
    migrations/              # goose .sql
    query/                   # sqlc .sql (запросы)
  deploy/
    docker/                  # Dockerfile.api / .worker / .dispatcher
    compose/docker-compose.yml
    k8s/                     # kustomize base + overlays/{dev,prod}
  test/integration/          # testcontainers-сценарии
  docs/
    DESIGN.md                # этот документ
    adr/                     # architecture decision records (короткие «почему»)
  .github/workflows/ci.yml
  Makefile                   # make up / test / lint / migrate
  sqlc.yaml
  go.mod
  README.md                  # английский, для портфолио
```

Принцип: `internal/domain` не импортирует ничего инфраструктурного. Стрелки зависимостей смотрят внутрь (Dependency Rule). Файл раздулся → значит делает слишком много, режем по ответственности.

---

## 9. Тестирование (реальное, не для галочки)

**Unit** (чистая логика, без инфраструктуры):
- расчёт backoff (растёт, ограничен, jitter в пределах);
- HMAC sign/verify (подпись совпадает; битая подпись отвергается);
- решение о ретрае (2xx→success; 5xx/таймаут→retry; исчерпал→exhausted);
- проверка replay-окна timestamp.

**Integration** (`testcontainers-go` поднимает настоящие Postgres+Redis+RabbitMQ):
- happy path: `POST /v1/events` → dispatcher → worker → доставлено на тестовый HTTP-стаб (получил корректную подпись);
- ретрай: стаб отвечает 500 дважды, потом 200 → delivery в итоге `success`, `attempt_count=3`;
- dead-letter: стаб всегда 500 → после N попыток `exhausted`, попал в DLQ;
- идемпотентность: два `POST` с одним `Idempotency-Key` → одно `message`;
- rate-limit: превышение → `429`;
- конкурентность: два dispatcher'а параллельно не берут одну delivery дважды (проверка `SKIP LOCKED`);
- graceful shutdown: SIGTERM во время доставки → взятое дорабатывается, новое не берётся.

**Гейт:** покрытие `internal/` ≥ **75%** (реалистично и честно), CI блокирует мерж при падении тестов/линта/покрытия.

---

## 10. Наблюдаемость и прод-обвязка

- **Health:** `/healthz` (жив), `/readyz` (зависимости доступны).
- **Метрики:** принято событий, доставок по статусам, латентность доставки (гистограмма), глубина очереди, число ретраев, размер DLQ.
- **Логи:** структурные JSON (`slog`) с `delivery_id`/`tenant_id` для трассировки.
- **K8s:** Deployment'ы `api`/`dispatcher`/`worker`, HPA (масштаб воркеров по нагрузке), ConfigMap/Secret, liveness/readiness-пробы; Postgres/Redis/RabbitMQ — как зависимости (в dev через манифесты/helm, в проде — managed). Локальный прогон в `kind`.

---

## 11. CI/CD (GitHub Actions)

Пайплайн на каждый push/PR:
1. `golangci-lint` + `go vet` (стиль/статанализ);
2. `go build ./...`;
3. `go test ./...` с реальными контейнерами (testcontainers) + порог покрытия;
4. сборка multi-stage Docker-образов `api`/`dispatcher`/`worker`;
5. (на master) push образов в GHCR.

Клиентский git-hook (pre-push) — advisory-ускорялка; **настоящий гейт — CI** (нельзя обойти). Это соответствует принципу «делай как в bigtech».

---

## 12. План по инкрементам (строим по кускам, каждый мержится и демается)

**Инкремент 1 — MVP-ядро (скелет, который реально работает):**
- `domain` + порты; Postgres (pgx+sqlc+goose); `api` с `POST /v1/events` и endpoint-CRUD; один `worker`, который поллит БД и доставляет **синхронно** (без брокера); ретрай через `next_attempt_at`; docker-compose (api+worker+postgres); первые unit- и integration-тесты; CI зелёный.
- *DoD:* `docker compose up` → отправил событие → оно доставлено на локальный стаб; `make test` зелёный на реальном Postgres.

**Инкремент 2 — надёжность (брокер + outbox + ретраи):**
- RabbitMQ; выделяем `dispatcher` (polling publisher, `FOR UPDATE SKIP LOCKED`); `worker` переезжает на consume из очереди; экспоненциальный backoff+jitter; DLQ; аудит попыток в `delivery_attempts`.
- *DoD:* тесты «ретрай до успеха» и «исчерпание→DLQ» зелёные на реальном RabbitMQ.

**Инкремент 3 — безопасность и корректность:**
- HMAC-подпись исходящих + timestamp/replay; идемпотентность (`Idempotency-Key` + Redis + UNIQUE); rate-limit (token bucket в Redis); ручной `retry` dead-letter.
- *DoD:* тесты подписи, идемпотентности, rate-limit (429) зелёные.

**Инкремент 4 — прод-обвязка и витрина:**
- Kustomize + прогон в `kind`; Prometheus-метрики + health; graceful shutdown; (stretch) circuit-breaker; нагрузочный smoke; английский README с диаграммой + API-докой + ADR'ы; финальный adversarial-ревью и вычистка.
- *DoD:* разворачивается в `kind`; README даёт «запусти за 2 минуты»; проект выглядит как коммерческий.

---

## 13. Definition of Done (весь проект)

- `docker compose up` поднимает всю систему; событие проходит путь приём→очередь→доставка на глазах.
- `make test` зелёный на **реальных** Postgres/Redis/RabbitMQ (testcontainers); покрытие ≥75%.
- Разворачивается в локальный `kind` по манифестам.
- CI зелёный: линт + vet + тесты + сборка образов.
- README (англ.) с диаграммой архитектуры, инструкцией запуска, API-докой; ADR'ы объясняют ключевые решения.
- Каждый коммит осмысленный и по частям (история читается как инженерная работа).

---

## 14. Риски и открытые вопросы

- **Кривая Go.** Снимается тем, что пишем вместе, я объясняю каждое решение, ты понимаешь код (не мержишь вслепую) — иначе не защитишь на собесе.
- **Объём.** Реалистично это несколько недель по вечерам. Инкременты дают ощутимый результат уже после #1.
- **Решено:** имя проекта — `relay`, module-path `github.com/c0dem4sters/relay`.
- **Решено:** `dispatcher` — **отдельный бинарь** (не горутина внутри `worker`), потому что у поллера БД и у HTTP-доставщика противоположные профили масштабирования: поллеров нужно мало (1–3, иначе лишняя нагрузка на БД), доставщиков — много (масштаб под fan-out). Чтобы разрез в v0.2 был бесшовным, уже в v0.1 держим логику в двух `internal`-пакетах: `internal/dispatch` (забрать созревшие deliveries, `FOR UPDATE SKIP LOCKED`) и `internal/delivery` (HTTP-запрос + решение о ретрае). В v0.1 единый бинарь `worker` вызывает оба в цикле; в v0.2 добавляется `cmd/dispatcher` (использует `dispatch` + публикует в брокер), а `worker` переходит на consume из очереди (`delivery`) — без переписывания, только перенос шва.
