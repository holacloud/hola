FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod main.go ./
RUN CGO_ENABLED=0 go build -o /notas .

FROM alpine:3.25
COPY --from=build /notas /notas
ENTRYPOINT ["/notas"]
