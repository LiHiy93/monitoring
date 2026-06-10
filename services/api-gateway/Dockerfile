FROM golang:1.22-alpine AS build
WORKDIR /app
COPY go.mod ./
COPY . .
# go mod tidy скачает зависимости и сгенерирует go.sum при сборке
RUN go mod tidy && CGO_ENABLED=0 GOOS=linux go build -o /service .

FROM alpine:3.20
COPY --from=build /service /service
ENTRYPOINT ["/service"]
