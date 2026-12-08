# Mileage Log module image.
FROM golang:1.22 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/mileage-log ./cmd/mileage-log

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/mileage-log /mileage-log
EXPOSE 8080
ENTRYPOINT ["/mileage-log", "serve"]
