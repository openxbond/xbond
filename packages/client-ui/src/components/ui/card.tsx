import * as React from "react";

import { cn, hasDirectChild } from "@/lib/utils";

function Card({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="card"
      className={cn(
        // Bento 2.0 card: frosted glass, hairline light edge and a soft
        // layered shadow. `bento-interactive` is opt-in for clickable cards.
        "bento rounded-card text-card-foreground p-5",
        className,
      )}
      {...props}
    />
  );
}

function CardHeader({
  className,
  children,
  ...props
}: React.ComponentProps<"div">) {
  // 原先靠 :has 在有 CardAction 直接子元素時把標題列改兩欄，改渲染時
  // 探測。標題列原帶的容器標記在倉內沒有任何查詢引用，隨容器查詢一併退場。
  const hasAction = hasDirectChild(children, CardAction, "card-action");
  return (
    <div
      data-slot="card-header"
      className={cn(
        "grid auto-rows-min grid-rows-[auto_auto] items-start gap-2 [.border-b]:pb-5",
        hasAction && "grid-cols-[1fr_auto]",
        className,
      )}
      {...props}
    >
      {children}
    </div>
  );
}

function CardTitle({
  className,
  children,
  ...props
}: React.ComponentProps<"h2">) {
  return (
    <h2
      data-slot="card-title"
      className={cn(
        // Cards are groups: below md the header steps back one size (14px
        // semibold, still foreground — muted would blur into CardDescription)
        // so 16px row titles outrank it (DESIGN.md 行動端基線).
        "text-body leading-tight font-semibold tracking-tight max-md:text-sm",
        className,
      )}
      {...props}
    >
      {children}
    </h2>
  );
}

function CardDescription({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="card-description"
      className={cn("text-sm text-muted-foreground", className)}
      {...props}
    />
  );
}

function CardAction({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="card-action"
      className={cn(
        "col-start-2 row-span-2 row-start-1 self-start justify-self-end",
        className,
      )}
      {...props}
    />
  );
}

function CardContent({ className, ...props }: React.ComponentProps<"div">) {
  return <div data-slot="card-content" className={className} {...props} />;
}

function CardFooter({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="card-footer"
      className={cn("flex items-center [.border-t]:pt-5", className)}
      {...props}
    />
  );
}

export {
  Card,
  CardHeader,
  CardFooter,
  CardTitle,
  CardAction,
  CardDescription,
  CardContent,
};
