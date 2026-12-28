FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd ./cmd
COPY internal ./internal
RUN go test ./... && CGO_ENABLED=0 go build -trimpath -o /chaos ./cmd/chaos

FROM scratch
COPY --from=build /chaos /chaos
USER 65532:65532
ENTRYPOINT ["/chaos"]
CMD ["compare"]
