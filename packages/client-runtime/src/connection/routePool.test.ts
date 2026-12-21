import { EnvironmentId } from "@t3tools/contracts";
import { describe, expect, it } from "@effect/vitest";
import * as Effect from "effect/Effect";
import * as Option from "effect/Option";

import {
  BearerConnectionProfile,
  TailcatConnectionProfile,
  type ConnectionCatalogEntry,
  type ConnectionRoute,
} from "./catalog.ts";
import { BearerConnectionTarget } from "./model.ts";
import type { ConnectionResolver } from "./resolver.ts";
import * as RoutePool from "./routePool.ts";

const ENV = EnvironmentId.make("env-pool");

function tailcatRoute(id: string): ConnectionRoute {
  return {
    target: new BearerConnectionTarget({ environmentId: ENV, label: "Host", connectionId: id }),
    profile: Option.some(
      new TailcatConnectionProfile({
        connectionId: id,
        environmentId: ENV,
        label: "Host",
        remotePort: 3773,
      }),
    ),
  };
}

function httpRoute(id: string, url: string): ConnectionRoute {
  return {
    target: new BearerConnectionTarget({ environmentId: ENV, label: "Host", connectionId: id }),
    profile: Option.some(
      new BearerConnectionProfile({
        connectionId: id,
        environmentId: ENV,
        label: "Host",
        httpBaseUrl: url,
        wsBaseUrl: url.replace(/^http/, "ws"),
      }),
    ),
  };
}

describe("ConnectionRoutePool", () => {
  it.effect("admits multiple Tailcat routes alongside HTTP routes up to six warm slots", () =>
    Effect.gen(function* () {
      const preparedIds: Array<string> = [];
      const resolver: ConnectionResolver["Service"] = {
        prepare: (entry) =>
          Effect.sync(() => {
            const id =
              entry.target._tag === "BearerConnectionTarget" ? entry.target.connectionId : "other";
            preparedIds.push(id);
            return {
              environmentId: ENV,
              label: "Host",
              httpBaseUrl: "http://127.0.0.1:4123/",
              socketUrl: "ws://127.0.0.1:4123/ws",
              httpAuthorization: null,
              target: entry.target,
              closeTransport: Effect.void,
            };
          }),
        prepareForUpdate: () => Effect.die("unused"),
      };
      const pool = yield* RoutePool.make(resolver);
      const routes: Array<ConnectionRoute> = [
        tailcatRoute("tailcat:env-pool:3773:1111111111111111"),
        tailcatRoute("tailcat:env-pool:3773:2222222222222222"),
        tailcatRoute("tailcat:env-pool:3773:3333333333333333"),
        httpRoute("http-1", "https://a.example.test/"),
        httpRoute("http-2", "https://b.example.test/"),
        httpRoute("http-3", "https://c.example.test/"),
        httpRoute("http-4", "https://d.example.test/"),
      ];
      const entry: ConnectionCatalogEntry = {
        target: routes[0]!.target,
        profile: routes[0]!.profile,
        alternateRoutes: routes.slice(1),
        enabled: true,
      };
      const selected = yield* pool.start(entry);
      expect(selected).toHaveLength(6);
      expect(
        selected.filter(
          (route) => Option.getOrNull(route.profile)?._tag === "TailcatConnectionProfile",
        ),
      ).toHaveLength(3);
      expect(
        selected.some(
          (route) =>
            route.target._tag === "BearerConnectionTarget" &&
            route.target.connectionId === "http-4",
        ),
      ).toBe(false);
    }).pipe(Effect.scoped),
  );
});
