# syntax=docker/dockerfile:1
ARG BOT_COMMIT=ae95d36b076eb491362453e7c1acb892f9257cd4
FROM --platform=$BUILDPLATFORM mcr.microsoft.com/dotnet/sdk:10.0.100 AS build
ARG BOT_COMMIT
WORKDIR /source
ADD https://github.com/6th-Maroon-Division/Discord_Bot.git#${BOT_COMMIT} ./
RUN dotnet restore SixMd.Bot.sln --locked-mode
RUN dotnet build SixMd.Bot.sln -c Release --no-restore -m:1 \
    && dotnet run --project tests/SixMd.Bot.Tests -c Release --no-build
RUN dotnet publish src/SixMd.Bot -c Release --no-restore -p:UseAppHost=false -o /out

FROM mcr.microsoft.com/dotnet/runtime:10.0
ARG BOT_COMMIT
LABEL org.opencontainers.image.revision="${BOT_COMMIT}"
WORKDIR /app
COPY --from=build /out/ ./
RUN mkdir state && chown 10001:10001 state && chmod 700 state
COPY --chmod=0555 entrypoint.sh /app/entrypoint.sh
USER 10001:10001
VOLUME ["/app/state"]
ENTRYPOINT ["/app/entrypoint.sh"]
CMD ["--production-state"]
