# Stage 1: Build Vue 3 Frontend
FROM node:22-alpine AS frontend-builder
WORKDIR /frontend

COPY src/frontend/package*.json ./
RUN npm ci || npm install

COPY src/frontend/ ./
RUN npm run build

# Stage 2: Build Go Server binary with embedded frontend
FROM golang:1.25-alpine AS server-builder
WORKDIR /server

COPY src/server/go.mod src/server/go.sum ./
RUN go mod download

COPY src/server/ ./
COPY --from=frontend-builder /frontend/dist ./dist

ARG BUILD=prod
ARG VERSION=0.0.0
ARG COMMIT_HASH=n/a
ARG BUILD_TIMESTAMP=n/a
ARG PACKAGE="github.com/killi1812/wfrp5e-character_sheet"

RUN CGO_ENABLED=0 GOOS=linux go build \
  -ldflags="-s -w -X '${PACKAGE}/app.Build=${BUILD}' -X '${PACKAGE}/app.Version=${VERSION}' -X '${PACKAGE}/app.CommitHash=${COMMIT_HASH}' -X '${PACKAGE}/app.BuildTimestamp=${BUILD_TIMESTAMP}'" \
  -o wfrp5ecs .

# Stage 3: Lightweight runtime image
FROM alpine:latest
WORKDIR /app

RUN apk add --no-cache ca-certificates

COPY --from=server-builder /server/wfrp5ecs .

ENV PORT=8080
ENV MONGO_CONN=mongodb://database:27017

EXPOSE 8080

ENTRYPOINT ["./wfrp5ecs"]
