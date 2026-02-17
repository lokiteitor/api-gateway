# API Gateway Single-Node — Especificacion Arquitectonica

---

## 1. Vision General del Sistema

### 1.1 Proposito del Sistema

El API Gateway es un reverse proxy programable de alto rendimiento que actua como punto unico de entrada para todas las peticiones HTTP dirigidas a servicios backend. Su funcion es centralizar concerns transversales — autenticacion, rate limiting, caching, CORS, rewrite de rutas y balanceo de carga — en un unico componente de infraestructura, eliminando la necesidad de reimplementar esta logica en cada servicio.

El sistema esta disenado para operar como **nodo unico** (single-node), priorizando simplicidad operacional sobre alta disponibilidad multi-nodo. Esto lo hace ideal como componente base de infraestructura para proyectos personales y equipos pequenos donde la complejidad de un cluster no se justifica.

### 1.2 Alcance Funcional

El gateway cubre las siguientes capacidades:

| Capacidad | Descripcion |
|---|---|
| **Routing** | Despacho de requests a backends basado en host, path y method, con soporte de path parameters y wildcards |
| **Header Manipulation** | Inyeccion, eliminacion y sobreescritura de headers en request y response |
| **JWT Validation** | Verificacion de tokens JWT (firma, expiracion, claims) como mecanismo de autenticacion |
| **CORS** | Configuracion de politicas Cross-Origin Resource Sharing por ruta |
| **Rate Limiting** | Control de tasa de requests por cliente usando Redis como store distribuido |
| **Caching** | Cache de respuestas HTTP en Redis con invalidacion por TTL |
| **Request Rewriting** | Transformacion de paths y query parameters antes del forwarding |
| **Load Balancing** | Distribucion de trafico entre multiples replicas de un mismo servicio backend |
| **Health Checks** | Verificacion periodica de salud de backends para remover nodos caidos del pool |
| **Observabilidad** | Metricas Prometheus, structured logging y request tracing |

**Fuera de alcance:**

- Clustering multi-nodo o sincronizacion entre gateways.
- Sistema de plugins dinamicos.
- Transformacion de body (no es un API transformation layer).
- Service discovery automatico (los backends se declaran en configuracion).
- gRPC proxying (solo HTTP/1.1 y HTTP/2 sobre TCP).
- WebSocket proxying (puede agregarse en el futuro, pero no es parte del alcance inicial).

### 1.3 Actores Principales

- **Cliente HTTP**: cualquier consumidor externo (browser, mobile app, CLI, otro servicio) que envia requests al gateway.
- **Operador**: persona que configura el gateway editando archivos JSON y desplegando el binario. No existe UI de administracion.
- **Servicios Backend**: aplicaciones HTTP que reciben trafico proxied por el gateway. Son agnósticos al gateway — solo reciben requests HTTP estandar.
- **Redis**: servicio externo que actua como store compartido para rate limiting y cache. No es un actor activo sino una dependencia de infraestructura.

---

## 2. Arquitectura del Sistema

### 2.1 Vista de Alto Nivel

```
                    ┌─────────────────────────────────────────────────┐
  Clients ────────► │              API Gateway (Go)                   │
   (HTTP)           │                                                 │
                    │  ┌───────────┐  ┌──────────────────────────┐    │
                    │  │  Listener │──│    Middleware Pipeline    │    │
                    │  │ (net/http)│  │                          │    │
                    │  └───────────┘  │  Recovery                │    │
                    │                 │  Request ID               │    │
                    │                 │  Logging                  │    │
                    │                 │  Metrics                  │    │
                    │                 │  CORS                    │    │
                    │                 │  Rate Limiter            │◄───┼──── Redis
                    │                 │  JWT Validator           │    │
                    │                 │  Header Modifier         │    │
                    │                 │  Request Rewriter        │    │
                    │                 │  Cache                   │◄───┼──── Redis
                    │                 └──────────┬───────────────┘    │
                    │                            │                    │
                    │                 ┌──────────▼───────────────┐    │
                    │                 │     Router / Matcher      │    │
                    │                 └──────────┬───────────────┘    │
                    │                            │                    │
                    │                 ┌──────────▼───────────────┐    │
                    │                 │     Load Balancer         │    │
                    │                 │  (per service/upstream)   │    │
                    │                 └──────────┬───────────────┘    │
                    │                            │                    │
                    │                 ┌──────────▼───────────────┐    │
                    │                 │   Reverse Proxy (httputil)│    │
                    │                 └──────────┬───────────────┘    │
                    └────────────────────────────┼────────────────────┘
                                                 │
                              ┌──────────────────┼──────────────────┐
                              ▼                  ▼                  ▼
                         Backend A          Backend B          Backend C
                        (n replicas)       (n replicas)       (n replicas)
```

### 2.2 Componentes Principales

#### 2.2.1 Config Loader

Responsable de leer, parsear y validar los archivos JSON de configuracion al arranque. Expone la configuracion como structs de Go tipados. Soporta recarga en caliente via signal SIGHUP: al recibir la senal, re-lee los archivos, valida la nueva configuracion y, si es valida, realiza un swap atomico usando `atomic.Pointer`. Si la validacion falla, la configuracion anterior se mantiene y se loguea el error.

**Archivos de configuracion:**

- `gateway.json` — configuracion global del servidor (puerto, timeouts, TLS, logging level, Redis).
- `routes.json` — definicion de rutas, upstreams, middlewares por ruta.

**Decisiones:**

- Dos archivos separados en lugar de uno monolitico: la configuracion del servidor cambia raramente, las rutas cambian con frecuencia. Esto permite recargar rutas sin riesgo de alterar configuracion critica del servidor.
- Validacion estricta al arranque: el gateway no inicia si la configuracion es invalida. Fail-fast.

#### 2.2.2 Router / Matcher

Componente que mapea cada request entrante a una ruta configurada. El matching se ejecuta en el siguiente orden de prioridad:

1. **Host** (opcional) — si la ruta define un host, debe coincidir.
2. **Path** — match exacto, por prefijo, o con path parameters (`:id`).
3. **Method** — si la ruta restringe methods, debe coincidir.

Se utiliza un **radix tree** (prefix tree) como estructura de datos para el routing. Esto ofrece lookup en O(k) donde k es la longitud del path, independiente del numero de rutas registradas. Go no tiene un radix tree en la stdlib, pero la implementacion es straightforward (~200 lineas) y evita dependencias externas.

**Trade-off:** Un radix tree custom requiere mas codigo que usar un simple slice con iteracion lineal, pero la diferencia de performance es significativa con mas de ~50 rutas. Dado que este gateway se reutilizara en multiples proyectos, es una inversion que se amortiza.

#### 2.2.3 Middleware Pipeline

Cada ruta tiene asociado un pipeline de middlewares. Los middlewares se implementan como funciones `func(http.Handler) http.Handler` — el patron estandar de Go. Se ejecutan en orden definido y cada uno puede:

- Modificar el request antes de pasarlo al siguiente.
- Cortocircuitar la cadena (ej: rate limiter retornando 429).
- Modificar el response despues de que el siguiente handler responde.

El pipeline se construye en tiempo de carga de configuracion (no en cada request). Los middlewares se componen en una cadena inmutable por ruta, eliminando overhead de decision en runtime.

**Middlewares implementados:**

| Middleware | Responsabilidad |
|---|---|
| `Recovery` | Captura panics, loguea stack trace, retorna 500. Siempre primero. |
| `RequestID` | Genera o propaga `X-Request-ID` para tracing. |
| `Logger` | Log estructurado de cada request (method, path, status, duration). |
| `Metrics` | Incrementa contadores y histogramas Prometheus. |
| `CORS` | Maneja preflight requests y headers CORS segun configuracion de la ruta. |
| `RateLimiter` | Evalua limites de tasa contra Redis. Retorna 429 si se excede. |
| `JWTValidator` | Valida token JWT del header Authorization. Retorna 401/403 si es invalido. |
| `HeaderModifier` | Agrega/remueve/sobreescribe headers segun configuracion. |
| `RequestRewriter` | Transforma path y query params antes del proxy. |
| `Cache` | Verifica cache en Redis. Si hay hit, retorna sin ir al backend. En miss, proxea y almacena la respuesta. |

**Orden de ejecucion:** el orden listado arriba es el orden de ejecucion. Esto es deliberado:

- Recovery va primero para capturar cualquier panic en middlewares posteriores.
- RequestID y Logger van temprano para que todo el pipeline tenga contexto de tracing.
- CORS va antes de auth porque los preflight OPTIONS no llevan credentials.
- RateLimiter va antes de JWT para evitar el costo de validacion criptografica en requests que ya excedieron su cuota.
- Cache va al final (mas cercano al backend) porque solo tiene sentido cachear respuestas de requests autenticados y autorizados.

#### 2.2.4 Load Balancer

Cada upstream (servicio backend) tiene su propia instancia de load balancer. El balanceador mantiene un pool de targets (host:port) y distribuye requests entre ellos.

**Algoritmo: Weighted Round Robin con health-awareness.**

- Cada target tiene un peso configurable (default 1).
- El algoritmo cicla entre targets proporcional a sus pesos.
- Los targets marcados como unhealthy se excluyen automaticamente del pool.
- Se usa un `atomic.Int64` como contador para evitar locks en el hot path.

**Trade-off:** Round Robin es predecible, debuggeable y suficiente para la mayoria de workloads. Least-connections seria mas optimo bajo cargas desiguales, pero requiere tracking de conexiones activas por target, anadiendo complejidad. Si se necesita en el futuro, el diseno permite agregar algoritmos alternativos via una interfaz `Balancer`.

#### 2.2.5 Health Checker

Goroutine dedicada que ejecuta checks periodicos contra cada target de cada upstream. El health check es un `GET` a un path configurable (default `/health`) con un timeout configurable (default 3s).

**Maquina de estados por target:**

```
Healthy ──(N fallos consecutivos)──► Unhealthy ──(M exitos consecutivos)──► Healthy
```

- `N` (umbral de fallo) y `M` (umbral de recuperacion) son configurables por upstream.
- Un target unhealthy se remueve del pool del load balancer.
- Un target que se recupera se reinserta automaticamente.

El estado de salud se almacena en un `sync.Map` indexado por target, leido por el load balancer sin locks.

#### 2.2.6 Reverse Proxy

Se utiliza `net/http/httputil.ReverseProxy` de la stdlib como base. Esto evita reimplementar la complejidad del proxying HTTP (hop-by-hop headers, chunked transfer, connection management).

**Personalizaciones sobre el ReverseProxy base:**

- `Director` customizado que aplica rewrite rules y header modifications.
- `Transport` customizado con connection pooling agresivo (ver seccion de decisiones tecnologicas).
- `ErrorHandler` que loguea errores de proxy y retorna respuestas consistentes.
- `ModifyResponse` para capturar respuestas y alimentar el cache.

Se mantiene **un pool de `ReverseProxy` instances por upstream**, no uno global. Esto permite configurar timeouts y transport settings diferentes por servicio backend.

#### 2.2.7 Redis Client

Wrapper delgado sobre un cliente Redis que expone dos interfaces de alto nivel:

- `RateLimitStore` — operaciones de sliding window rate limiting.
- `CacheStore` — GET/SET con TTL para respuestas HTTP serializadas.

El cliente usa **connection pooling** y **pipelining** para minimizar round-trips a Redis.

**Decisión: Redis como unica dependencia externa.**

Redis es la opcion correcta para rate limiting y cache en este contexto porque:

- Es rapido (operaciones sub-millisecond).
- Soporta TTL nativo.
- El rate limiting con sliding window se implementa eficientemente con sorted sets y un solo script Lua atomico.
- Es una dependencia ya comun en la mayoria de stacks.
- Si Redis no esta disponible, el gateway opera en modo degradado: rate limiting se desactiva (fail-open) y cache se bypasea. El gateway nunca se cae por falta de Redis.

#### 2.2.8 Observabilidad

**Logging:**

- `log/slog` (stdlib desde Go 1.21) con output JSON.
- Log estructurado con campos: `request_id`, `method`, `path`, `status`, `duration_ms`, `upstream`, `client_ip`.
- Niveles: DEBUG, INFO, WARN, ERROR. Configurable en `gateway.json`.

**Metricas:**

- Exposicion via endpoint `/metrics` en formato Prometheus.
- Metricas clave:
  - `gateway_requests_total` (counter) — por ruta, method, status code.
  - `gateway_request_duration_seconds` (histogram) — latencia end-to-end.
  - `gateway_upstream_request_duration_seconds` (histogram) — latencia solo del backend.
  - `gateway_upstream_health` (gauge) — estado de cada target (1=healthy, 0=unhealthy).
  - `gateway_rate_limit_rejected_total` (counter) — requests rechazados por rate limiting.
  - `gateway_cache_hits_total` / `gateway_cache_misses_total` (counters).

**Trade-off:** Se usa la biblioteca `prometheus/client_golang` como unica dependencia de observabilidad. OpenTelemetry seria mas completo pero agrega complejidad significativa y dependencias pesadas. Prometheus es el estandar de facto y cubre el 95% de las necesidades de observabilidad de este sistema.

---

## 3. Decisiones Tecnologicas

### 3.1 Go como Lenguaje

**Justificacion:**

- Goroutines y scheduler nativos permiten manejar decenas de miles de conexiones concurrentes con bajo footprint de memoria.
- `net/http` y `net/http/httputil` proveen un reverse proxy de produccion en la stdlib.
- Compilacion a binario estatico simplifica despliegue: un solo archivo, sin runtime, sin dependencias del sistema.
- Garbage collector de baja latencia (sub-millisecond pauses desde Go 1.19+).
- Ecosystem maduro para infraestructura de red.

**Trade-off:** Go no tiene generics maduros para abstracciones complejas de tipo, pero en un reverse proxy esto no es una limitacion real. El codigo de networking y middleware es inherentemente concreto.

### 3.2 `net/http` como Servidor HTTP

Se usa el servidor HTTP de la stdlib directamente, sin frameworks.

**Justificacion:**

- Production-ready: es el mismo servidor que usan sistemas como Kubernetes, CockroachDB, y Caddy.
- Control total sobre el handler pipeline.
- Sin overhead de framework.
- HTTP/2 soportado nativamente con TLS.

**Configuración del servidor:**

```go
server := &http.Server{
    Addr:              ":8080",
    Handler:           gateway,
    ReadHeaderTimeout: 10 * time.Second,
    ReadTimeout:       30 * time.Second,
    WriteTimeout:      60 * time.Second,
    IdleTimeout:       120 * time.Second,
    MaxHeaderBytes:    1 << 20, // 1MB
}
```

**Trade-off:** Frameworks como Fiber (basado en fasthttp) ofrecen mayor throughput raw en benchmarks sinteticos, pero `fasthttp` no soporta HTTP/2 y tiene incompatibilidades con el ecosistema estandar de Go. La diferencia de performance en workloads reales de proxy (donde el bottleneck es el backend, no el gateway) es negligible.

### 3.3 Transport HTTP Customizado

```go
transport := &http.Transport{
    MaxIdleConns:        1000,
    MaxIdleConnsPerHost: 100,
    MaxConnsPerHost:     250,
    IdleConnTimeout:     90 * time.Second,
    TLSHandshakeTimeout: 10 * time.Second,
    DisableCompression:  true,
    ForceAttemptHTTP2:   true,
    WriteBufferSize:     64 * 1024,
    ReadBufferSize:      64 * 1024,
}
```

**Decisiones clave:**

- `MaxIdleConnsPerHost: 100` — agresivo pero necesario para evitar connection churn bajo carga. El default de Go (2) es insuficiente para un proxy.
- `DisableCompression: true` — el gateway no debe comprimir/descomprimir en transito. Esto lo deben manejar los backends y el cliente final. Elimina CPU overhead innecesario.
- Buffers de 64KB — balancea uso de memoria con reduccion de syscalls para payloads tipicos de API (JSON de 1-50KB).

### 3.4 Redis Client: `github.com/redis/go-redis/v9`

**Justificacion:**

- Cliente mas maduro y mantenido del ecosistema Go.
- Soporte nativo de connection pooling, pipelining y scripting Lua.
- Context-aware (cancelacion y timeouts propagados).

**Trade-off:** `rueidis` es mas rapido en benchmarks gracias a su client-side caching y auto-pipelining, pero su API es menos convencional y la documentacion es menos extensa. `go-redis` es la opcion segura y suficientemente rapida para este caso de uso.

### 3.5 Configuracion JSON

**Justificacion de JSON sobre YAML/TOML:**

- Parsing nativo en Go sin dependencias (`encoding/json`).
- No tiene ambiguedades de indentacion (a diferencia de YAML).
- Estricto por defecto — no permite valores implicitos o coerciones sorpresivas.
- Ubiquamente entendido.

**Trade-off:** JSON no soporta comentarios. Esto se mitiga con un campo `"_comment"` convencional en los objetos de configuracion que es ignorado por el parser.

### 3.6 Radix Tree para Routing

**Justificacion:**

- Lookup O(k) independiente del numero de rutas.
- Soporte natural de path parameters y wildcards.
- Footprint de memoria bajo (nodos compartidos por prefijo comun).

**Implementacion propia vs dependencia:**

Se implementa un radix tree custom (~200-300 lineas). Esto evita depender de routers externos (chi, gorilla/mux, httprouter) y permite control total del matching logic, incluyendo host-based routing integrado.

**Trade-off:** Mas codigo propio para mantener, pero el radix tree de routing es una estructura bien entendida y estable — no cambiara con frecuencia.

### 3.7 Rate Limiting: Sliding Window con Lua en Redis

**Algoritmo:** Sliding Window Log usando un sorted set de Redis.

```lua
-- Rate limit script (atomico en Redis)
local key = KEYS[1]
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local limit = tonumber(ARGV[3])

redis.call('ZREMRANGEBYSCORE', key, 0, now - window)
local count = redis.call('ZCARD', key)

if count < limit then
    redis.call('ZADD', key, now, now .. '-' .. math.random(1000000))
    redis.call('EXPIRE', key, math.ceil(window / 1000))
    return {0, limit - count - 1}  -- allowed, remaining
end

return {1, 0}  -- rejected, remaining=0
```

**Justificacion:**

- Sliding window es mas justo que fixed window (evita el problema de burst en los bordes de ventana).
- Script Lua garantiza atomicidad sin race conditions.
- Un solo round-trip a Redis por evaluacion.

**Trade-off:** Sliding window log usa mas memoria en Redis que un counter simple (almacena cada timestamp), pero para rate limits tipicos (ej: 1000 req/min) el overhead es minimo (~50KB por cliente activo). Para volumen extremo, se podria migrar a sliding window counter (menos preciso pero O(1) en memoria).

**Keying strategy:** por defecto, la key de rate limiting se construye como `rl:{route_name}:{client_identifier}`. El identificador del cliente se extrae en este orden de prioridad:

1. Claim del JWT (configurable, ej: `sub`).
2. Header `X-Forwarded-For` (primer IP).
3. IP remota del socket.

---

## 4. Flujos Principales

### 4.1 Flujo: Request Estandar (Happy Path)

```
1. Cliente envia HTTP request al gateway (ej: GET /api/users/123)
2. Listener acepta la conexion (net/http)
3. Recovery middleware wraps el handler
4. RequestID middleware genera UUID v4 o propaga X-Request-ID existente
5. Logger middleware registra inicio del request
6. Metrics middleware inicia timer
7. CORS middleware verifica origin — si es preflight, responde y cortocircuita
8. RateLimiter consulta Redis:
   - Si cuota excedida → responde 429 con headers Retry-After, X-RateLimit-*
   - Si permitido → continua
9. JWTValidator extrae token del header Authorization:
   - Verifica firma con la clave publica/secreta configurada
   - Verifica expiracion (exp claim)
   - Verifica issuer (iss claim) si esta configurado
   - Si invalido → responde 401
   - Si valido → inyecta claims en el context del request
10. HeaderModifier aplica transformaciones configuradas:
    - Add: agrega headers nuevos
    - Set: sobreescribe headers existentes
    - Remove: elimina headers
11. RequestRewriter transforma el path:
    - Ej: /api/users/123 → /v2/users/123 (strip prefix + add prefix)
12. Cache middleware busca en Redis con key = hash(method + path + relevant headers):
    - Si hit y no expirado → responde directamente desde cache, cortocircuita
    - Si miss → continua
13. Router matchea el path contra el radix tree → obtiene la ruta y upstream
14. Load Balancer selecciona un target healthy del upstream (weighted round robin)
15. ReverseProxy envia el request al target seleccionado:
    - Usa transport con connection pooling
    - Propaga headers (excepto hop-by-hop)
    - Propaga el body sin buffering
16. Backend responde
17. ReverseProxy recibe la respuesta
18. Cache middleware almacena la respuesta en Redis si la ruta tiene cache habilitado
    y el status code es cacheable (200, 301, 404 por config)
19. Metrics middleware registra duracion y status code
20. Logger middleware loguea request completado
21. Response se envia al cliente
```

### 4.2 Flujo: Health Check de Backends

```
1. Al arranque, el HealthChecker inicia una goroutine por upstream
2. Cada goroutine ejecuta un ticker con el intervalo configurado (default 10s)
3. En cada tick, para cada target del upstream:
   a. Envia GET al path de health check (ej: /health) con timeout de 3s
   b. Si responde 2xx:
      - Incrementa contador de exitos consecutivos
      - Resetea contador de fallos
      - Si exitos >= umbral de recuperacion y target estaba unhealthy:
        → Marca como healthy, reinserta en pool del load balancer
        → Loguea "[INFO] target recovered: backend-a:8080"
   c. Si falla (timeout, error de conexion, status != 2xx):
      - Incrementa contador de fallos consecutivos
      - Resetea contador de exitos
      - Si fallos >= umbral de fallo y target estaba healthy:
        → Marca como unhealthy, remueve del pool del load balancer
        → Loguea "[WARN] target unhealthy: backend-a:8080"
4. Si todos los targets de un upstream estan unhealthy:
   → Loguea "[ERROR] all targets unhealthy for upstream: user-service"
   → Requests a ese upstream reciben 503 Service Unavailable
```

### 4.3 Flujo: Recarga de Configuracion (Hot Reload)

```
1. Operador modifica routes.json
2. Operador envia SIGHUP al proceso del gateway (kill -HUP <pid>)
3. Signal handler captura SIGHUP
4. Config Loader re-lee routes.json
5. Validacion:
   a. Syntaxis JSON valida
   b. Todos los campos requeridos presentes
   c. Upstreams tienen al menos un target
   d. Rate limit values son positivos
   e. JWT keys existen en el filesystem si estan configuradas
6. Si validacion falla:
   → Loguea "[ERROR] config reload failed: <detalle>"
   → Configuracion anterior se mantiene intacta
   → Gateway continua operando normalmente
7. Si validacion exitosa:
   → Construye nuevo radix tree de routing
   → Construye nuevos middleware pipelines por ruta
   → Swap atomico via atomic.Pointer
   → Loguea "[INFO] config reloaded successfully"
   → Requests en vuelo continuan con la config anterior (no se interrumpen)
   → Nuevos requests usan la nueva configuracion
```

### 4.4 Flujo: Rate Limiting con Sliding Window

```
1. Request llega al middleware RateLimiter
2. Extrae client identifier (JWT claim > X-Forwarded-For > Remote IP)
3. Construye Redis key: "rl:{route_name}:{client_id}"
4. Ejecuta script Lua atomico en Redis:
   a. Remueve entradas fuera de la ventana (ZREMRANGEBYSCORE)
   b. Cuenta entradas restantes (ZCARD)
   c. Si count < limit:
      - Agrega entrada con timestamp actual (ZADD)
      - Setea TTL de la key
      - Retorna: allowed=true, remaining=limit-count-1
   d. Si count >= limit:
      - Retorna: allowed=false, remaining=0
5. Si Redis no esta disponible:
   → Fail-open: permite el request
   → Loguea "[WARN] rate limiter unavailable, fail-open"
6. Si allowed:
   → Agrega response headers: X-RateLimit-Limit, X-RateLimit-Remaining, X-RateLimit-Reset
   → Continua al siguiente middleware
7. Si rejected:
   → Responde 429 Too Many Requests
   → Agrega headers: X-RateLimit-Limit, X-RateLimit-Remaining, Retry-After
```

### 4.5 Flujo: Caching de Respuestas

```
1. Request llega al middleware Cache
2. Verifica si la ruta tiene cache habilitado y el method es GET (solo cachea GETs)
3. Construye cache key: hash(method + path + sorted(vary_headers))
4. GET en Redis con la key
5. Si hit:
   a. Deserializa respuesta almacenada (status code, headers, body)
   b. Agrega header X-Cache: HIT
   c. Responde directamente al cliente
   d. Cortocircuita el pipeline — no va al backend
6. Si miss:
   a. Pasa el request al siguiente handler (proxy al backend)
   b. Captura la respuesta del backend usando un ResponseRecorder
   c. Si el status code es cacheable (configurable, default: 200):
      - Serializa la respuesta (status, headers, body)
      - SET en Redis con TTL configurado por ruta
   d. Agrega header X-Cache: MISS
   e. Envia la respuesta al cliente
7. Si Redis no esta disponible:
   → Bypasea cache silenciosamente
   → Loguea "[WARN] cache unavailable, bypassing"
```

---

## 5. Estrategia de Despliegue con Docker

### 5.1 Imagen Docker del Gateway

```dockerfile
# Build stage
FROM golang:1.24-alpine AS builder

RUN apk add --no-cache git ca-certificates

WORKDIR /build

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -ldflags="-s -w -X main.version=$(git describe --tags --always)" \
    -o /gateway ./cmd/gateway

# Runtime stage
FROM scratch

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /gateway /gateway

EXPOSE 8080 9090

ENTRYPOINT ["/gateway"]
```

**Decisiones:**

- **Multi-stage build**: imagen final basada en `scratch` (~10MB). Sin shell, sin utilities, superficie de ataque minima.
- **CGO_ENABLED=0**: binario completamente estatico, no depende de libc.
- **Puerto 8080**: trafico de API (configurable).
- **Puerto 9090**: metricas Prometheus y health endpoint del propio gateway.
- **`-ldflags="-s -w"`**: strip de debug symbols y DWARF, reduce tamano del binario ~30%.

### 5.2 Docker Compose

```yaml
services:
  gateway:
    build:
      context: .
      dockerfile: Dockerfile
    ports:
      - "8080:8080"   # API traffic
      - "9090:9090"   # Metrics / admin
    volumes:
      - ./config:/etc/gateway/config:ro
    environment:
      - GATEWAY_CONFIG_DIR=/etc/gateway/config
      - GATEWAY_LOG_LEVEL=info
    depends_on:
      redis:
        condition: service_healthy
    restart: unless-stopped
    deploy:
      resources:
        limits:
          cpus: "2.0"
          memory: 512M
    healthcheck:
      test: ["CMD", "/gateway", "healthcheck"]
      interval: 10s
      timeout: 3s
      retries: 3
      start_period: 5s

  redis:
    image: redis:7-alpine
    ports:
      - "6379:6379"
    volumes:
      - redis_data:/data
    command: >
      redis-server
      --maxmemory 256mb
      --maxmemory-policy allkeys-lru
      --save ""
      --appendonly no
      --tcp-keepalive 60
      --timeout 300
    healthcheck:
      test: ["CMD", "redis-cli", "ping"]
      interval: 5s
      timeout: 3s
      retries: 3
    restart: unless-stopped
    deploy:
      resources:
        limits:
          cpus: "1.0"
          memory: 384M

volumes:
  redis_data:
```

### 5.3 Servicios

| Servicio | Imagen | Proposito | Puertos |
|---|---|---|---|
| `gateway` | Build local | API Gateway | 8080 (API), 9090 (metrics) |
| `redis` | `redis:7-alpine` | Rate limiting + Cache store | 6379 |

### 5.4 Dependencias

- **gateway → redis**: el gateway depende de Redis pero opera en modo degradado si no esta disponible (fail-open en rate limiting, bypass en cache). La directiva `depends_on` con health check asegura que Redis este listo antes de iniciar el gateway.

### 5.5 Consideraciones de Entorno

**Configuracion por entorno:**

Los archivos JSON de configuracion se montan como volumen. Para diferentes entornos (dev, staging, prod), se mantienen diferentes directorios de configuracion:

```
config/
├── dev/
│   ├── gateway.json
│   └── routes.json
├── staging/
│   ├── gateway.json
│   └── routes.json
└── prod/
    ├── gateway.json
    └── routes.json
```

El directorio activo se controla via la variable de entorno `GATEWAY_CONFIG_DIR`.

**Variables de entorno soportadas:**

| Variable | Default | Descripcion |
|---|---|---|
| `GATEWAY_CONFIG_DIR` | `/etc/gateway/config` | Directorio con archivos de configuracion |
| `GATEWAY_LOG_LEVEL` | `info` | Nivel de logging (debug, info, warn, error) |
| `GATEWAY_REDIS_URL` | `redis://localhost:6379` | URL de conexion a Redis (override del JSON) |

**Notas sobre variables de entorno:** las variables de entorno solo aplican para valores que cambian entre ambientes de despliegue (connection strings, log level). La logica de negocio (rutas, rate limits, CORS policies) siempre vive en los archivos JSON.

**Seguridad:**

- La imagen final no tiene shell — no se puede hacer exec into the container.
- El gateway corre como proceso unico (PID 1) sin privileges extras.
- Las claves JWT se montan como volumen read-only, nunca se embeben en la imagen.
- Redis se configura sin persistencia (`--save "" --appendonly no`) porque los datos son efimeros (cache y contadores de rate limiting). Esto elimina overhead de I/O disco.

**Recursos:**

- Gateway: 2 CPUs, 512MB RAM. Go es eficiente en memoria — un proxy con 10k conexiones concurrentes usa ~200MB.
- Redis: 1 CPU, 384MB RAM (256MB para datos, resto para overhead del proceso). La politica `allkeys-lru` asegura que Redis nunca exceda su limite de memoria, evictando las keys menos usadas.

---

## 6. Estructura del Proyecto

```
api-gateway/
├── cmd/
│   └── gateway/
│       └── main.go                  # Entry point, wiring, signal handling
├── internal/
│   ├── config/
│   │   ├── config.go                # Structs de configuracion, parsing, validacion
│   │   └── loader.go                # Lectura de archivos, hot reload, atomic swap
│   ├── server/
│   │   └── server.go                # Setup de http.Server, graceful shutdown
│   ├── router/
│   │   ├── tree.go                  # Radix tree implementation
│   │   └── router.go                # Route matching, handler dispatch
│   ├── middleware/
│   │   ├── recovery.go
│   │   ├── requestid.go
│   │   ├── logger.go
│   │   ├── metrics.go
│   │   ├── cors.go
│   │   ├── ratelimit.go
│   │   ├── jwt.go
│   │   ├── headers.go
│   │   ├── rewriter.go
│   │   └── cache.go
│   ├── proxy/
│   │   ├── proxy.go                 # ReverseProxy wrapper, transport config
│   │   └── balancer.go              # Load balancer (weighted round robin)
│   ├── health/
│   │   └── checker.go               # Background health checking
│   └── redis/
│       ├── client.go                # Redis connection, pooling
│       ├── ratelimit.go             # Rate limit store (Lua scripts)
│       └── cache.go                 # Cache store (serialization, TTL)
├── config/
│   └── dev/
│       ├── gateway.json
│       └── routes.json
├── Dockerfile
├── docker-compose.yml
├── go.mod
└── go.sum
```

---

## 7. Ejemplo de Configuracion

### gateway.json

```json
{
  "_comment": "Configuracion global del API Gateway",
  "server": {
    "host": "0.0.0.0",
    "port": 8080,
    "admin_port": 9090,
    "read_header_timeout": "10s",
    "read_timeout": "30s",
    "write_timeout": "60s",
    "idle_timeout": "120s",
    "max_header_bytes": 1048576,
    "graceful_shutdown_timeout": "30s"
  },
  "redis": {
    "url": "redis://redis:6379",
    "pool_size": 50,
    "min_idle_conns": 10,
    "dial_timeout": "5s",
    "read_timeout": "3s",
    "write_timeout": "3s"
  },
  "logging": {
    "level": "info",
    "format": "json"
  },
  "metrics": {
    "enabled": true,
    "path": "/metrics"
  }
}
```

### routes.json

```json
{
  "routes": [
    {
      "name": "user-service",
      "host": "api.example.com",
      "paths": ["/api/users", "/api/users/:id"],
      "methods": ["GET", "POST", "PUT", "DELETE"],
      "strip_prefix": "/api",
      "add_prefix": "/v2",
      "upstream": {
        "targets": [
          {"address": "user-svc-1:8080", "weight": 3},
          {"address": "user-svc-2:8080", "weight": 2},
          {"address": "user-svc-3:8080", "weight": 1}
        ],
        "health_check": {
          "path": "/health",
          "interval": "10s",
          "timeout": "3s",
          "healthy_threshold": 2,
          "unhealthy_threshold": 3
        }
      },
      "middlewares": {
        "cors": {
          "allowed_origins": ["https://app.example.com"],
          "allowed_methods": ["GET", "POST", "PUT", "DELETE"],
          "allowed_headers": ["Authorization", "Content-Type"],
          "max_age": 3600
        },
        "rate_limit": {
          "requests": 1000,
          "window": "60s",
          "key_by": "jwt:sub"
        },
        "jwt": {
          "secret_file": "/etc/gateway/keys/jwt-secret.key",
          "algorithm": "HS256",
          "required_claims": {
            "iss": "auth.example.com"
          }
        },
        "headers": {
          "request": {
            "add": {"X-Gateway": "api-gateway"},
            "set": {"X-Forwarded-Proto": "https"},
            "remove": ["X-Internal-Debug"]
          },
          "response": {
            "add": {"X-Response-Time": "$duration"},
            "remove": ["Server", "X-Powered-By"]
          }
        },
        "cache": {
          "enabled": true,
          "ttl": "300s",
          "methods": ["GET"],
          "status_codes": [200],
          "vary_headers": ["Authorization"]
        }
      }
    },
    {
      "name": "public-assets",
      "paths": ["/static/*"],
      "methods": ["GET"],
      "upstream": {
        "targets": [
          {"address": "cdn-origin:8080", "weight": 1}
        ]
      },
      "middlewares": {
        "cache": {
          "enabled": true,
          "ttl": "3600s",
          "methods": ["GET"],
          "status_codes": [200, 301, 404]
        }
      }
    }
  ]
}
```

---

Esta especificacion cubre la arquitectura completa del API Gateway single-node. El diseno prioriza performance (connection pooling agresivo, radix tree routing, zero-allocation middleware pipeline), simplicidad operacional (un binario, dos JSON files, un Redis) y mantenibilidad (estructura de proyecto clara, middlewares desacoplados, observabilidad integrada). Cada decision esta justificada con trade-offs explicitos y alternativas consideradas.
