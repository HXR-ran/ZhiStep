FROM golang:alpine AS build
WORKDIR /src
ENV GO111MODULE=off CGO_ENABLED=0
COPY . .
RUN go build -trimpath -ldflags="-s -w" -o /out/zhistep .

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
ENV TZ=Asia/Shanghai
WORKDIR /app
COPY --from=build /out/zhistep /app/ZhiStep
COPY deploy/demo-data.json /app/classroom-data.json
COPY deploy/demo-data.rev /app/classroom-data.json.rev
ENV PORT=8000
EXPOSE 8000
CMD ["/app/ZhiStep"]
