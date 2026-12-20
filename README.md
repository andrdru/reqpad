# reqpad

Локальная утилита для ручного и полуавтоматического тестирования HTTP API: сценарии в YAML-подобном DSL, форма параметров и пошаговый прогон в веб-UI, импорт из `curl`, сохранение изменённых переменных обратно в сценарий.

## Запуск

```sh
make build
./bin/reqpad                      # сервер на http://127.0.0.1:8080
./bin/reqpad -listen 127.0.0.1:9090
```

Требуются системные `bash`, `curl`, `jq`.

## Служебные подкоманды

- `reqpad __fn <NAME> [args...]` — вызов функции DSL (stdin — `OUT`, stdout — значение).
- `reqpad __fn-list` — JSON с реестром функций и их арностью.
- `reqpad -listen <addr> __fn ...` — флаги можно указывать и перед подкомандой.

## Формат сценария

Сценарий — валидный YAML (`vars` — плоский маппинг, `steps` — маппинг шагов):

```yaml
entrypoint: ../examples/custom/run-custom.sh

vars:
  COMPANY_ID: 12345
  USER_ID: 0                      # will be set with first step
  REQUEST_ID: RAND_UUID()         # генератор
  API_URL: https://api.example.local

steps:
  create_user:
    vars:
      IDEMPODENCY: RAND_UUID()    # локально для шага, в файл не пишется
    script: |
      if USER_ID != 0 { break }
      curl -X POST ${API_URL}/users \
        -H "Idempotency-Key: ${IDEMPODENCY}" \
        -d '{"company_id": ${COMPANY_ID}}'
      assert STATUS == 201, "user not created"
      USER_ID = JQ(".id")
```

В `vars` комментарии — `#`, в `script` — DSL с `//`-комментариями и `\`-переносами.

## Логи прогонов

Каждый прогон пишет JSONL-события в `logs/<сценарий>_<YYYYMMDD-HHMMSS>.log` (каталог `-logs`, по умолчанию `logs` рядом со сценариями; при совпадении секунды — суффикс `-2`). Каталог создаётся с правами `0700`, файлы — `0600`; логи содержат тела ответов и значения переменных, поэтому не публикуйте их. Значения заголовков `Authorization`, `Cookie`, `X-Api-Key` и `curl -u` в событии `request` маскируются (`***`).

## Зарезервированные слова DSL

Их нельзя использовать как имена переменных (`vars`, `steps.<name>.vars`); также зарезервированы префиксы `REQ_` / `req_` и служебные переменные окружения (`PATH`, `TMPDIR`, `BASH_ENV`, `HOME`, `IFS`, `SHELL`). Валидация сценария вернёт ошибку с номером строки.

### Системные слова DSL

`if`, `else`, `assert`, `break`, `fail`, `exists`, `contains`, `matches`, `true`, `false`, `STATUS`, `OUT`, `EXIT`, `HEADER`

### Зарезервированные имена под std-функции

`RAND_UUID`, `RAND_UUID7`, `RAND_HEX`, `RAND_STRING`, `RAND_INT`, `NOW`, `ENV`, `JQ`

### Расшифровка и применение

| Слово | Расшифровка | Применение |
|---|---|---|
| `if` | условие | `if <cond> { ... }` |
| `else` | иначе | `if <cond> { ... } else { ... }` |
| `assert` | проверка | `assert <cond>, "сообщение"` |
| `break` | выход из шага | `if USER_ID != 0 { break }` — штатное завершение шага (`stopped`), прогон продолжается |
| `fail` | ошибка | `fail "текст"` — остановка прогона |
| `exists` | существует | `if exists VAR { ... }` — проверка объявления переменной |
| `contains` | содержит | `if OUT contains "ok" { ... }` — подстрока |
| `matches` | совпадает | `if OUT matches "^[0-9]+$" { ... }` — POSIX ERE |
| `true` | истина | булев литерал (`FLAG: true`) |
| `false` | ложь | булев литерал (`FLAG: false`) |
| `STATUS` | HTTP-статус | `assert STATUS == 201, "не создано"` — код ответа `curl` |
| `OUT` | вывод | `USER_ID = JQ(".id")`, `assert OUT == "..."` — stdout команды / тело ответа `curl` |
| `EXIT` | код возврата | `assert EXIT == 0, "..."` — код возврата последней команды |
| `HEADER` | заголовок | `HEADER("X-Request-Id")` — значение заголовка ответа `curl` |

| Функция | Расшифровка | Применение |
|---|---|---|
| `RAND_UUID` | UUID v4 | `IDEMPODENCY: RAND_UUID()` |
| `RAND_UUID7` | UUID v7 (по времени) | `ID: RAND_UUID7()` |
| `RAND_HEX(n)` | случайные n hex-символов | `${RAND_HEX(16)}` |
| `RAND_STRING(n)` | случайная строка длины n | `${RAND_STRING(32)}` |
| `RAND_INT(a, b)` | целое в [a, b] включительно | `CODE = RAND_INT(1000, 9999)` |
| `NOW(fmt)` | текущее время, по умолчанию RFC3339 | `TS = NOW("2006-01-02 15:04:05")` |
| `ENV("NAME")` | значение переменной окружения (ошибка, если не задана) | `TOKEN = ENV("API_TOKEN")` |
| `JQ(filter)` | разбор JSON из `OUT` через `jq -r` | `USER_ID = JQ(".id")`, `${JQ(".token")}` |

Имена std-функций пишутся с `()` при вызове; зарегистрировать пользовательскую функцию с уже занятым именем нельзя — конфликт имён даёт ошибку старта.
