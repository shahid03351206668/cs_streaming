"use client";

import { useEffect, useState } from "react";
import { useParams, useRouter } from "next/navigation";
import { ArrowLeft, Download, File as FileIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import {
  adminGetDispute, adminGetDisputeChat,
  type Dispute, type DisputeChatMessage, type DisputeUser,
} from "@/lib/api";

const fmt = (iso: string) =>
  new Date(iso).toLocaleString("en-GB", {
    day: "2-digit", month: "short", year: "numeric", hour: "2-digit", minute: "2-digit",
  });

const nameOf = (u?: DisputeUser) => (u ? `${u.first_name} ${u.last_name}` : "Unknown");

export default function DisputeChatPage() {
  const { id } = useParams<{ id: string }>();
  const router = useRouter();

  const [dispute, setDispute] = useState<Dispute | null>(null);
  const [messages, setMessages] = useState<DisputeChatMessage[]>([]);
  const [found, setFound] = useState(true);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  useEffect(() => {
    Promise.all([adminGetDispute(id), adminGetDisputeChat(id)])
      .then(([d, c]) => {
        setDispute(d.data.data);
        setMessages(c.data.data ?? []);
        setFound(c.data.found);
      })
      .catch(() => setError("Could not load the chat room."))
      .finally(() => setLoading(false));
  }, [id]);

  const client = dispute?.contract?.client;
  const freelancer = dispute?.contract?.freelancer;
  const roleOf = (senderId: string) =>
    senderId === client?.id ? "client" : senderId === freelancer?.id ? "freelancer" : "other";

  return (
    <div className="space-y-6">
      <div className="flex items-center gap-3">
        <Button variant="ghost" size="icon" onClick={() => router.back()}>
          <ArrowLeft className="h-4 w-4" />
        </Button>
        <div>
          <h1 className="text-2xl font-bold tracking-tight">Chat Room</h1>
          <p className="text-muted-foreground text-sm">
            {dispute
              ? `${nameOf(client)} (client) and ${nameOf(freelancer)} (freelancer) · ${dispute.contract?.title ?? ""}`
              : "Conversation between the two parties"}
          </p>
        </div>
      </div>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">
            Messages {messages.length > 0 && `(${messages.length})`}
          </CardTitle>
        </CardHeader>
        <CardContent>
          {loading ? (
            <Skeleton className="h-48 w-full" />
          ) : error ? (
            <p className="text-sm text-red-600 py-6 text-center">{error}</p>
          ) : !found || messages.length === 0 ? (
            <p className="text-sm text-muted-foreground py-6 text-center">
              {found ? "No messages in this conversation." : "These two users have no chat for this job."}
            </p>
          ) : (
            <div className="space-y-3">
              {messages.map((m) => {
                const role = roleOf(m.sender_id);
                const isClient = role === "client";
                return (
                  <div key={m.id} className={`flex ${isClient ? "justify-start" : "justify-end"}`}>
                    <div
                      className={`max-w-[75%] rounded-lg border p-3 space-y-1 ${
                        isClient
                          ? "bg-blue-50 dark:bg-blue-950"
                          : "bg-purple-50 dark:bg-purple-950"
                      }`}
                    >
                      <p className="text-xs font-semibold">
                        {nameOf(m.sender ?? (isClient ? client : freelancer))}{" "}
                        <span className="font-normal text-muted-foreground capitalize">· {role}</span>
                      </p>
                      {m.content && <p className="text-sm whitespace-pre-wrap">{m.content}</p>}
                      {(m.attachments ?? []).map((a) =>
                        a.file_type === "image" ? (
                          <a key={a.id} href={a.url} target="_blank" rel="noopener noreferrer">
                            {/* eslint-disable-next-line @next/next/no-img-element */}
                            <img src={a.url} alt={a.file_name} className="max-h-60 rounded-md border" />
                          </a>
                        ) : a.file_type === "audio" ? (
                          <audio key={a.id} src={a.url} controls className="w-full" />
                        ) : (
                          <a
                            key={a.id}
                            href={a.url}
                            target="_blank"
                            rel="noopener noreferrer"
                            className="flex items-center gap-2 text-sm underline"
                          >
                            <FileIcon className="h-4 w-4" />
                            {a.file_name || "Attachment"}
                            <Download className="h-3 w-3" />
                          </a>
                        )
                      )}
                      <p className="text-[11px] text-muted-foreground">{fmt(m.created_at)}</p>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
