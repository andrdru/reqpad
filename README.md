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

## Зарезервированные слова DSL

Их нельзя использовать как имена переменных (`vars`, `steps.<name>.vars`); валидация сценария вернёт ошибку с номером строки.

| Слово | Назначение |
|---|---|
| `if`, `else` | условный блок: `if <cond> { ... } else { ... }` |
| `assert` | проверка: `assert <cond>, "сообщение"` |
| `break` | штатное завершение шага |
| `fail` | остановка прогона: `fail "сообщение"` |
| `exists` | проверка объявления переменной: `exists VAR` |
| `contains`, `matches` | операторы сравнения строк (подстрока / регулярное выражение) |
| `true`, `false` | булевы литералы |
| `STATUS` | HTTP-код ответа `curl` |
| `OUT` | stdout последней команды / тело ответа `curl` |
| `EXIT` | код возврата последней команды |
| `HEADER` | специальная функция: `HEADER("имя")` — заголовок ответа `curl` |

Имена функций реестра (`RAND_UUID`, `JQ`, `NOW`, ...) пишутся с `()` при вызове; зарегистрировать пользовательскую функцию с уже занятым именем нельзя — конфликт имён даёт ошибку старта.
